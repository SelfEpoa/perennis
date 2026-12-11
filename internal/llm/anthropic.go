package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// AnthropicClient 适配 Anthropic Messages API（/v1/messages）。
type AnthropicClient struct {
	BaseURL      string
	APIKey       string
	Model        string
	Timeout      time.Duration
	ExtraHeaders map[string]string

	http *http.Client
	once sync.Once
}

func NewAnthropic(baseURL, apiKey, model string, timeout time.Duration, headers map[string]string) *AnthropicClient {
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	base := strings.TrimRight(baseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	return &AnthropicClient{
		BaseURL:      base,
		APIKey:       apiKey,
		Model:        model,
		Timeout:      timeout,
		ExtraHeaders: headers,
	}
}

func (c *AnthropicClient) Name() string { return "anthropic:" + c.Model }

func (c *AnthropicClient) client() *http.Client {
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

type anBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`

	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	ToolUseID string `json:"tool_use_id,omitempty"`
	Content   any    `json:"content,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`

	Source *struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	} `json:"source,omitempty"`
}

type anMessage struct {
	Role    string    `json:"role"`
	Content []anBlock `json:"content"`
}

type anTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anRequest struct {
	Model       string      `json:"model"`
	System      string      `json:"system,omitempty"`
	Messages    []anMessage `json:"messages"`
	MaxTokens   int         `json:"max_tokens"`
	Temperature float64     `json:"temperature,omitempty"`
	Stream      bool        `json:"stream"`
	Tools       []anTool    `json:"tools,omitempty"`
	StopSeqs    []string    `json:"stop_sequences,omitempty"`
}

func toAnMessages(msgs []Message) []anMessage {
	out := make([]anMessage, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case RoleTool:
			// Anthropic 要求 tool_result 放在 user 消息的内容块里。
			var blocks []anBlock
			for _, b := range m.Blocks {
				if b.Type != BlockToolResult {
					continue
				}
				blocks = append(blocks, anBlock{
					Type:      "tool_result",
					ToolUseID: b.ResultFor,
					Content:   b.Text,
					IsError:   b.IsError,
				})
			}
			if len(blocks) > 0 {
				// 合并到上一条 user 消息，避免连续同角色。
				if n := len(out); n > 0 && out[n-1].Role == "user" {
					out[n-1].Content = append(out[n-1].Content, blocks...)
				} else {
					out = append(out, anMessage{Role: "user", Content: blocks})
				}
			}
		case RoleSystem:
			// 系统消息由顶层 system 字段承载，此处降级为 user。
			out = append(out, anMessage{Role: "user", Content: []anBlock{{Type: "text", Text: m.PlainText()}}})
		default:
			var blocks []anBlock
			for _, b := range m.Blocks {
				switch b.Type {
				case BlockText:
					if b.Text != "" {
						blocks = append(blocks, anBlock{Type: "text", Text: b.Text})
					}
				case BlockImage:
					if mt, data, ok := parseDataURL(b.ImageURL); ok {
						blocks = append(blocks, anBlock{Type: "image", Source: &struct {
							Type      string `json:"type"`
							MediaType string `json:"media_type"`
							Data      string `json:"data"`
						}{Type: "base64", MediaType: mt, Data: data}})
					}
				case BlockToolUse:
					input := b.Input
					if len(input) == 0 {
						input = json.RawMessage("{}")
					}
					if !json.Valid(input) {
						input = json.RawMessage("{}")
					}
					blocks = append(blocks, anBlock{Type: "tool_use", ID: b.ToolUseID, Name: b.ToolName, Input: input})
				}
			}
			if len(blocks) == 0 {
				blocks = append(blocks, anBlock{Type: "text", Text: "…"})
			}
			out = append(out, anMessage{Role: m.Role, Content: blocks})
		}
	}
	return out
}

func parseDataURL(s string) (mime, data string, ok bool) {
	if !strings.HasPrefix(s, "data:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(s, "data:")
	idx := strings.Index(rest, ";base64,")
	if idx < 0 {
		return "", "", false
	}
	return rest[:idx], rest[idx+len(";base64,"):], true
}

func (c *AnthropicClient) Stream(req Request, emit Emitter) (*Response, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 2048
	}
	body := anRequest{
		Model:       req.ModelName(c.Model),
		System:      req.System,
		Messages:    toAnMessages(req.Messages),
		MaxTokens:   maxTokens,
		Temperature: req.Temperature,
		Stream:      true,
		StopSeqs:    req.Stop,
	}
	if len(req.Tools) > 0 {
		for _, t := range req.Tools {
			body.Tools = append(body.Tools, anTool{Name: t.Name, Description: t.Description, InputSchema: t.Schema})
		}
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
			continue
		}
		return out, nil
	}
	return nil, fmt.Errorf("anthropic 请求失败（已重试）: %w", lastErr)
}

func (c *AnthropicClient) do(payload []byte) (*http.Response, error) {
	url := c.BaseURL
	if strings.HasSuffix(url, "/messages") {
		// 已完整
	} else if strings.HasSuffix(url, "/v1") || strings.HasSuffix(url, "/v1/") {
		url += "/messages"
	} else {
		url += "/v1/messages"
	}
	hreq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "text/event-stream")
	hreq.Header.Set("anthropic-version", "2023-06-01")
	if c.APIKey != "" {
		// 同时给两种头，兼容把 Anthropic 协议放在网关后面的情形。
		hreq.Header.Set("x-api-key", c.APIKey)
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

type anEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Text string `json:"text"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *struct {
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (c *AnthropicClient) consume(resp *http.Response, emit Emitter) (*Response, error) {
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "event-stream") {
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		var full struct {
			Content []struct {
				Type  string          `json:"type"`
				Text  string          `json:"text"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
			StopReason string `json:"stop_reason"`
			Usage      struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &full); err != nil {
			return nil, &APIError{Status: 502, Body: string(raw)}
		}
		msg := Message{Role: RoleAssistant}
		for _, blk := range full.Content {
			switch blk.Type {
			case "text":
				if blk.Text != "" {
					msg.Blocks = append(msg.Blocks, Block{Type: BlockText, Text: blk.Text})
					if emit != nil {
						_ = emit(Chunk{Text: blk.Text})
					}
				}
			case "tool_use":
				msg.Blocks = append(msg.Blocks, Block{Type: BlockToolUse, ToolUseID: blk.ID, ToolName: blk.Name, Input: blk.Input})
				if emit != nil {
					_ = emit(Chunk{ToolStart: &ToolCallStart{ID: blk.ID, Name: blk.Name}})
					_ = emit(Chunk{ToolArgsDelta: string(blk.Input)})
				}
			}
		}
		return &Response{
			Message:      msg,
			FinishReason: full.StopReason,
			Usage:        Usage{PromptTokens: full.Usage.InputTokens, CompletionTokens: full.Usage.OutputTokens},
			Raw:          raw,
		}, nil
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var (
		text     strings.Builder
		thinking strings.Builder
		blocks   = map[int]*Block{}
		order    []int
		usage    Usage
		finish   string
	)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev anEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				usage.PromptTokens = ev.Message.Usage.InputTokens
				usage.CompletionTokens = ev.Message.Usage.OutputTokens
			}
		case "content_block_start":
			if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
				blocks[ev.Index] = &Block{Type: BlockToolUse, ToolUseID: ev.ContentBlock.ID, ToolName: ev.ContentBlock.Name}
				order = append(order, ev.Index)
				if emit != nil {
					if err := emit(Chunk{ToolStart: &ToolCallStart{ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name}}); err != nil {
						return nil, err
					}
				}
			}
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				text.WriteString(ev.Delta.Text)
				if emit != nil {
					if err := emit(Chunk{Text: ev.Delta.Text}); err != nil {
						return nil, err
					}
				}
			case "thinking_delta":
				thinking.WriteString(ev.Delta.Thinking)
				if emit != nil {
					if err := emit(Chunk{Thinking: ev.Delta.Thinking}); err != nil {
						return nil, err
					}
				}
			case "input_json_delta":
				if b, ok := blocks[ev.Index]; ok {
					b.Input = append(b.Input, []byte(ev.Delta.PartialJSON)...)
				}
				if emit != nil {
					if err := emit(Chunk{ToolArgsDelta: ev.Delta.PartialJSON}); err != nil {
						return nil, err
					}
				}
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				finish = ev.Delta.StopReason
			}
			if ev.Usage != nil {
				usage.CompletionTokens = ev.Usage.OutputTokens
			}
		case "error":
			msg := "未知错误"
			if ev.Error != nil {
				msg = ev.Error.Type + ": " + ev.Error.Message
			}
			return nil, fmt.Errorf("anthropic 流式错误: %s", msg)
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return nil, fmt.Errorf("读取流时出错: %w", err)
	}

	msg := Message{Role: RoleAssistant}
	if text.Len() > 0 {
		msg.Blocks = append(msg.Blocks, Block{Type: BlockText, Text: text.String()})
	}
	for _, i := range order {
		b := blocks[i]
		if len(b.Input) == 0 || !json.Valid(b.Input) {
			b.Input = json.RawMessage("{}")
		}
		msg.Blocks = append(msg.Blocks, *b)
	}
	return &Response{Message: msg, FinishReason: finish, Usage: usage}, nil
}
