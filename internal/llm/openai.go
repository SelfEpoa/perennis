package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// OpenAIClient 兼容 OpenAI /chat/completions 协议，
// 也覆盖 DeepSeek、Moonshot、Qwen、vLLM、OneAPI 等所有兼容实现。
type OpenAIClient struct {
	BaseURL      string
	APIKey       string
	Model        string
	Timeout      time.Duration
	ExtraHeaders map[string]string

	http *http.Client
	once sync.Once
}

func NewOpenAI(baseURL, apiKey, model string, timeout time.Duration, headers map[string]string) *OpenAIClient {
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	return &OpenAIClient{
		BaseURL:      strings.TrimRight(baseURL, "/"),
		APIKey:       apiKey,
		Model:        model,
		Timeout:      timeout,
		ExtraHeaders: headers,
	}
}

func (c *OpenAIClient) Name() string { return "openai:" + c.Model }

func (c *OpenAIClient) client() *http.Client {
	c.once.Do(func() {
		c.http = &http.Client{
			Timeout: c.Timeout,
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
			},
		}
	})
	return c.http
}

type oaToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type oaMessage struct {
	Role       string       `json:"role"`
	Content    any          `json:"content,omitempty"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
	Name       string       `json:"name,omitempty"`
}

type oaRequest struct {
	Model         string        `json:"model"`
	Messages      []oaMessage   `json:"messages"`
	Stream        bool          `json:"stream"`
	Temperature   float64       `json:"temperature,omitempty"`
	MaxTokens     int           `json:"max_tokens,omitempty"`
	Tools         []oaTool      `json:"tools,omitempty"`
	StreamOptions *oaStreamOpts `json:"stream_options,omitempty"`
	Stop          []string      `json:"stop,omitempty"`
}

type oaStreamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

type oaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

// oaContentPart 用于多模态 content 数组。
type oaContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL *struct {
		URL string `json:"url"`
	} `json:"image_url,omitempty"`
}

func toOAMessages(system string, msgs []Message) []oaMessage {
	out := make([]oaMessage, 0, len(msgs)+1)
	if strings.TrimSpace(system) != "" {
		out = append(out, oaMessage{Role: "system", Content: system})
	}
	for _, m := range msgs {
		switch m.Role {
		case RoleTool:
			for _, b := range m.Blocks {
				if b.Type != BlockToolResult {
					continue
				}
				out = append(out, oaMessage{
					Role:       "tool",
					ToolCallID: b.ResultFor,
					Content:    b.Text,
				})
			}
		default:
			var texts []string
			var parts []oaContentPart
			var calls []oaToolCall
			for _, b := range m.Blocks {
				switch b.Type {
				case BlockText:
					if b.Text != "" {
						texts = append(texts, b.Text)
						parts = append(parts, oaContentPart{Type: "text", Text: b.Text})
					}
				case BlockImage:
					parts = append(parts, oaContentPart{
						Type: "image_url",
						ImageURL: &struct {
							URL string `json:"url"`
						}{URL: b.ImageURL},
					})
				case BlockToolUse:
					calls = append(calls, oaToolCall{
						ID:   b.ToolUseID,
						Type: "function",
						Function: struct {
							Name      string `json:"name,omitempty"`
							Arguments string `json:"arguments,omitempty"`
						}{Name: b.ToolName, Arguments: string(b.Input)},
					})
				}
			}
			msg := oaMessage{Role: m.Role, ToolCalls: calls}
			switch {
			case len(parts) > 1 || (len(parts) == 1 && parts[0].Type == "image_url"):
				msg.Content = parts
			case len(texts) > 0:
				msg.Content = strings.Join(texts, "\n")
			case len(calls) > 0:
				msg.Content = nil
			}
			out = append(out, msg)
		}
	}
	return out
}

func (c *OpenAIClient) Stream(req Request, emit Emitter) (*Response, error) {
	body := oaRequest{
		Model:         req.ModelName(c.Model),
		Messages:      toOAMessages(req.System, req.Messages),
		Stream:        true,
		Temperature:   req.Temperature,
		MaxTokens:     req.MaxTokens,
		StreamOptions: &oaStreamOpts{IncludeUsage: true},
		Stop:          req.Stop,
	}
	if body.MaxTokens == 0 {
		body.MaxTokens = c.maxTokensDefault()
	}
	if len(req.Tools) > 0 {
		body.Tools = make([]oaTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			var ot oaTool
			ot.Type = "function"
			ot.Function.Name = t.Name
			ot.Function.Description = t.Description
			ot.Function.Parameters = t.Schema
			body.Tools = append(body.Tools, ot)
		}
	}
	if req.JSONMode {
		// 部分兼容实现支持 response_format，失败时静默忽略。
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*attempt) * 800 * time.Millisecond)
		}
		resp, err := c.do(payload)
		if err != nil {
			lastErr = err
			if ae, ok := err.(*APIError); ok && !isRetryable(ae.Status) {
				return nil, err
			}
			continue
		}
		out, err := c.consume(resp, emit)
		if err != nil {
			lastErr = err
			if ae, ok := err.(*APIError); ok && !isRetryable(ae.Status) {
				return nil, err
			}
			continue
		}
		return out, nil
	}
	return nil, fmt.Errorf("openai 请求失败（已重试）: %w", lastErr)
}

func (c *OpenAIClient) maxTokensDefault() int { return 2048 }

func (c *OpenAIClient) do(payload []byte) (*http.Response, error) {
	url := c.BaseURL
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}
	hreq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "text/event-stream")
	if c.APIKey != "" {
		hreq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	for k, v := range c.ExtraHeaders {
		hreq.Header.Set(k, v)
	}
	resp, err := c.client().Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("连接模型服务失败: %w", err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return nil, &APIError{Status: resp.StatusCode, Body: string(raw)}
	}
	return resp, nil
}

type oaChunk struct {
	ID      string `json:"id"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role             string       `json:"role"`
			Content          string       `json:"content"`
			ReasoningContent string       `json:"reasoning_content"`
			Reasoning        string       `json:"reasoning"`
			ToolCalls        []oaToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

func (c *OpenAIClient) consume(resp *http.Response, emit Emitter) (*Response, error) {
	defer resp.Body.Close()

	contentType := resp.Header.Get("Content-Type")
	// 某些兼容实现忽略 stream 参数，直接返回完整 JSON。
	if !strings.Contains(contentType, "event-stream") {
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		return c.consumeNonStream(raw, emit)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		text     strings.Builder
		thinking strings.Builder
		calls    = map[int]*Block{}
		order    []int
		usage    Usage
		finish   string
	)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var ch oaChunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			continue
		}
		if ch.Usage != nil {
			usage.PromptTokens = ch.Usage.PromptTokens
			usage.CompletionTokens = ch.Usage.CompletionTokens
		}
		for _, choice := range ch.Choices {
			d := choice.Delta
			if d.ReasoningContent != "" {
				thinking.WriteString(d.ReasoningContent)
				if emit != nil {
					if err := emit(Chunk{Thinking: d.ReasoningContent}); err != nil {
						return nil, err
					}
				}
			} else if d.Reasoning != "" {
				thinking.WriteString(d.Reasoning)
				if emit != nil {
					if err := emit(Chunk{Thinking: d.Reasoning}); err != nil {
						return nil, err
					}
				}
			}
			if d.Content != "" {
				text.WriteString(d.Content)
				if emit != nil {
					if err := emit(Chunk{Text: d.Content}); err != nil {
						return nil, err
					}
				}
			}
			for i, tc := range d.ToolCalls {
				idx := i
				if tc.Index != nil {
					idx = *tc.Index
				}
				blk, ok := calls[idx]
				if !ok {
					blk = &Block{Type: BlockToolUse}
					calls[idx] = blk
					order = append(order, idx)
				}
				if tc.ID != "" {
					blk.ToolUseID = tc.ID
				}
				if tc.Function.Name != "" {
					blk.ToolName = tc.Function.Name
					if emit != nil {
						if err := emit(Chunk{ToolStart: &ToolCallStart{ID: blk.ToolUseID, Name: blk.ToolName}}); err != nil {
							return nil, err
						}
					}
				}
				if tc.Function.Arguments != "" {
					blk.Input = append(blk.Input, []byte(tc.Function.Arguments)...)
					if emit != nil {
						if err := emit(Chunk{ToolArgsDelta: tc.Function.Arguments}); err != nil {
							return nil, err
						}
					}
				}
			}
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				finish = *choice.FinishReason
			}
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return nil, fmt.Errorf("读取流时出错: %w", err)
	}

	sort.Ints(order)
	msg := Message{Role: RoleAssistant}
	if text.Len() > 0 {
		msg.Blocks = append(msg.Blocks, Block{Type: BlockText, Text: text.String()})
	}
	for _, i := range order {
		b := calls[i]
		if b.ToolUseID == "" {
			b.ToolUseID = fmt.Sprintf("call_%d", i)
		}
		if len(b.Input) == 0 {
			b.Input = json.RawMessage("{}")
		}
		msg.Blocks = append(msg.Blocks, *b)
	}
	return &Response{Message: msg, FinishReason: finish, Usage: usage}, nil
}

func (c *OpenAIClient) consumeNonStream(raw []byte, emit Emitter) (*Response, error) {
	var full struct {
		Choices []struct {
			Message struct {
				Content          string       `json:"content"`
				ReasoningContent string       `json:"reasoning_content"`
				ToolCalls        []oaToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &full); err != nil {
		return nil, &APIError{Status: 502, Body: string(raw)}
	}
	msg := Message{Role: RoleAssistant}
	var out Response
	out.Raw = raw
	if len(full.Choices) > 0 {
		ch := full.Choices[0]
		if ch.Message.Content != "" {
			msg.Blocks = append(msg.Blocks, Block{Type: BlockText, Text: ch.Message.Content})
			if emit != nil {
				_ = emit(Chunk{Text: ch.Message.Content})
			}
		}
		for _, tc := range ch.Message.ToolCalls {
			input := json.RawMessage(tc.Function.Arguments)
			if len(input) == 0 {
				input = json.RawMessage("{}")
			}
			msg.Blocks = append(msg.Blocks, Block{
				Type:      BlockToolUse,
				ToolUseID: tc.ID,
				ToolName:  tc.Function.Name,
				Input:     input,
			})
			if emit != nil {
				_ = emit(Chunk{ToolStart: &ToolCallStart{ID: tc.ID, Name: tc.Function.Name}})
				_ = emit(Chunk{ToolArgsDelta: tc.Function.Arguments})
			}
		}
		out.FinishReason = ch.FinishReason
	}
	out.Message = msg
	out.Usage = Usage{PromptTokens: full.Usage.PromptTokens, CompletionTokens: full.Usage.CompletionTokens}
	return &out, nil
}

func cmpStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
