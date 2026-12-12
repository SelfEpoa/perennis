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
	// Reasoning 是推理强度，映射到 thinking.budget_tokens。
	Reasoning string
	// ThinkingMode 显式指定 thinking.type（disabled / enabled / adaptive / between_tools）。
	// 留空则按 Reasoning 推导。
	ThinkingMode string
	// ThinkingBudget 显式指定 thinking.budget_tokens；0 表示按 Reasoning 推导。
	ThinkingBudget int
	// Effort 显式指定 output_config.effort（low…max）；留空则按 Reasoning 推导。
	// 它与 ThinkingBudget 是两个不同的旋钮：预算决定「能想多久」，
	// effort 决定「肯想多深」，所以分开配置。
	Effort string
	// MaxTokensDefault 是这个端点「没显式指定时」的输出上限。
	// 辅助请求（内心评估 / 记忆编码 / 摘要）靠它拿到本端点的值。
	MaxTokensDefault int
	// Retry 是失败重试策略。
	Retry RetryPolicy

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
	// Thinking 开启扩展思考。开启时官方要求 temperature 必须为 1，
	// 所以下面发请求时会把 temperature 置 0（omitempty 就不会序列化）。
	Thinking *anThinking `json:"thinking,omitempty"`
	// OutputConfig 承载 effort 这种新式强度旋钮（low…max）。
	OutputConfig *anOutputConfig `json:"output_config,omitempty"`
}

type anThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type anOutputConfig struct {
	Effort string `json:"effort,omitempty"`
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
					Content:   toolResultText(b),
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
					u := b.MediaURL()
					if mt, data, ok := parseDataURL(u); ok {
						blocks = append(blocks, anBlock{Type: "image", Source: &struct {
							Type      string `json:"type"`
							MediaType string `json:"media_type"`
							Data      string `json:"data"`
						}{Type: "base64", MediaType: mt, Data: data}})
					} else {
						// Anthropic 的 image 块只收 base64，远端 URL 必须退化成文本，
						// 否则整轮请求会 400（而用户只是想让模型看一张网图）。
						blocks = append(blocks, anBlock{Type: "text", Text: "[图片] " + u})
					}
				case BlockAudio:
					if mt, data, ok := parseDataURL(b.MediaURL()); ok {
						blocks = append(blocks, anBlock{Type: "text", Text: fmt.Sprintf("[音频 %s，%d 字节 base64] 当前 Anthropic 协议不支持音频输入。", mt, len(data))})
					} else {
						blocks = append(blocks, anBlock{Type: "text", Text: "[音频] " + b.MediaURL()})
					}
				case BlockVideo:
					blocks = append(blocks, anBlock{Type: "text", Text: "[视频] " + b.MediaURL()})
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

// toolResultText 把工具结果的文本提取出来。空的 tool_result 在 Anthropic 上
// 会被当成非法参数，而模态工具成功时我们确实不需要返回任何文字，
// 所以这里给一个不会干扰语义的占位符。
func toolResultText(b Block) string {
	if strings.TrimSpace(b.Text) == "" {
		if b.IsError {
			return "（无说明）"
		}
		return "（已加载）"
	}
	return b.Text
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

func (c *AnthropicClient) Stream(ctx context.Context, req Request, emit Emitter) (*Response, error) {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		// 不写死 2048：辅助端点常常只要几百 token，用本端点配置的值更合理。
		maxTokens = c.MaxTokensDefault
	}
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
	// 扩展思考：根据强度选择 thinking.type 或 output_config.effort。
	//
	// 三种形态分别对应：
	//   - adaptive / between_tools：直接给 type，预算交给模型；
	//   - minimal/low/medium/high/xhigh/max：给 enabled + budget_tokens（官方硬要求
	//     ≥1024 且 < max_tokens），同时把同名的 effort 一并下发（新模型用它，老模型忽略）；
	//   - none / off：什么都不发。
	//
	// 开了 thinking 就不能显式传 temperature，所以这里统一让出。
	if t, oc := c.thinkingConfig(req.ReasoningEffort, maxTokens); t != nil || oc != nil {
		body.Thinking = t
		body.OutputConfig = oc
		body.Temperature = 0
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	resp, err := retryLoop(ctx, c.Retry, func() (*Response, error) {
		r, err := c.do(ctx, payload)
		if err != nil {
			return nil, err
		}
		return c.consume(r, emit)
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// reasoningBudget 把推理强度映射到 Anthropic 的 thinking.budget_tokens。
// 官方要求 budget_tokens ≥ 1024 且 < max_tokens。
//
// 强度 → 预算的对应关系是按官方文档的量级铺开的：
// minimal 1024 / low 2048 / medium 4096 / high 8192 / xhigh 16384 / max 32000。
// adaptive / between_tools 不用固定预算（前者交给模型决定，后者是开关语义）。
func (c *AnthropicClient) reasoningBudget(reqLevel string, maxTokens int) int {
	level := normalizeLevel(reqLevel)
	if level == "" {
		level = normalizeLevel(c.Reasoning)
	}
	var want int
	switch level {
	case "minimal":
		want = 1024
	case "low":
		want = 2048
	case "medium":
		want = 4096
	case "high":
		want = 8192
	case "xhigh":
		want = 16384
	case "max":
		want = 32000
	default:
		return 0
	}
	if maxTokens > 0 && want >= maxTokens {
		want = maxTokens - 512
	}
	if want < 1024 {
		return 0
	}
	return want
}

// thinkingConfig 决定这次请求怎么表达「思考强度」。
//
// 三个旋钮各管一件事，互不代替：
//   - ThinkingMode：thinking.type（disabled / enabled / adaptive / between_tools），留空则推导；
//   - ThinkingBudget：thinking.budget_tokens，只对 enabled 有意义；
//   - Effort：output_config.effort，新版模型用它表达深度，留空则跟强度走。
func (c *AnthropicClient) thinkingConfig(reqLevel string, maxTokens int) (*anThinking, *anOutputConfig) {
	level := normalizeLevel(reqLevel)
	if level == "" {
		level = normalizeLevel(c.Reasoning)
	}

	// 模式：显式配置优先，否则由强度推导。
	mode := strings.ToLower(strings.TrimSpace(c.ThinkingMode))
	if mode == "" {
		switch level {
		case "":
			return nil, nil
		case "adaptive", "between_tools":
			// 这两种是模式语义，旧代码把它们当成强度值存，这里兼容回来。
			mode = level
		case "none":
			mode = "disabled"
		case "off":
			return nil, nil
		default:
			mode = "enabled"
		}
	}

	switch mode {
	case "disabled":
		// 显式关闭：只发 disabled，不回吐 effort。
		return &anThinking{Type: "disabled"}, nil
	case "adaptive", "between_tools":
		// 预算交给模型；effort 与它不冲突，可以一并下发。
		return &anThinking{Type: mode}, c.effortConfig(level)
	}

	// enabled：必须有合法预算。显式预算优先，否则按强度推导。
	budget := c.ThinkingBudget
	if budget <= 0 {
		budget = c.reasoningBudget(level, maxTokens)
	}
	if budget <= 0 {
		// 用户显式选了 enabled 但既没填预算、强度也是关闭的：
		// 给一个中性默认值，而不是默默什么都不发（那会让开关看起来失灵）。
		budget = 4096
	}
	if budget > 0 && maxTokens > 0 && budget >= maxTokens {
		budget = maxTokens - 512
	}
	if budget < 1024 {
		// 放不下最小预算——宁可不开，也不要发一个非法的 budget。
		return nil, nil
	}
	return &anThinking{Type: "enabled", BudgetTokens: budget}, c.effortConfig(level)
}

// effortConfig 返回 output_config；显式配置优先，否则按强度推导。
func (c *AnthropicClient) effortConfig(level string) *anOutputConfig {
	if v := strings.ToLower(strings.TrimSpace(c.Effort)); v != "" {
		if anthropicEfforts[v] {
			return &anOutputConfig{Effort: v}
		}
		return nil
	}
	if anthropicEfforts[level] {
		return &anOutputConfig{Effort: level}
	}
	return nil
}

// anthropicEfforts 是 Anthropic output_config.effort 的官方枚举。
// 见 anthropic-sdk-python 的 OutputConfigParam.effort：low / medium / high / xhigh / max。
var anthropicEfforts = map[string]bool{
	"low": true, "medium": true, "high": true, "xhigh": true, "max": true,
}

// normalizeLevel 归一化任意写法到小写标准值；不认识就返回空。
func normalizeLevel(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max",
		"adaptive", "between_tools":
		return v
	}
	return ""
}

func (c *AnthropicClient) do(ctx context.Context, payload []byte) (*http.Response, error) {
	url := c.BaseURL
	if strings.HasSuffix(url, "/messages") {
		// 已完整
	} else if strings.HasSuffix(url, "/v1") || strings.HasSuffix(url, "/v1/") {
		url += "/messages"
	} else {
		url += "/v1/messages"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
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
