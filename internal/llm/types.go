package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 统一的消息/内容块模型：既能无损映射到 OpenAI 的扁平格式，
// 也能映射到 Anthropic 的 content blocks 格式。

const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

const (
	BlockText       = "text"
	BlockToolUse    = "tool_use"
	BlockToolResult = "tool_result"
	BlockThinking   = "thinking"
	BlockImage      = "image"
	BlockAudio      = "audio"
	BlockVideo      = "video"
)

type Block struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`

	// tool_use
	ToolUseID string          `json:"tool_use_id,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`

	// tool_result
	ResultFor string `json:"result_for,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`

	// image / audio / video
	// ImageURL 历史上只装了图片；现在媒体统一用 URL / MimeType / Data 三件套，
	// ImageURL 继续保留是为了兼容已有的存量和测试。
	ImageURL string `json:"image_url,omitempty"`
	// URL 是远端地址（http/https 或 data:）。
	URL string `json:"url,omitempty"`
	// MimeType 是媒体类型，例如 image/png、audio/wav、video/mp4。
	MimeType string `json:"mime_type,omitempty"`
	// Data 是 base64 编码的媒体字节（不含 data: 前缀）。
	Data string `json:"data,omitempty"`
	// AudioFormat 是 OpenAI audio 块要求的格式名（wav / mp3 / …）。
	AudioFormat string `json:"audio_format,omitempty"`
	// Caption 是媒体块旁边的说明文字（模型看到图时需要的上下文）。
	Caption string `json:"caption,omitempty"`
}

// MediaURL 返回可以直接塞进请求的地址：优先远端地址，
// 否则用 base64 数据拼一个 data: URL。
func (b Block) MediaURL() string {
	if b.URL != "" {
		return b.URL
	}
	if b.ImageURL != "" {
		return b.ImageURL
	}
	if b.Data != "" {
		mime := b.MimeType
		if mime == "" {
			mime = "application/octet-stream"
		}
		return "data:" + mime + ";base64," + b.Data
	}
	return ""
}

type Message struct {
	Role   string  `json:"role"`
	Blocks []Block `json:"blocks"`
}

func TextMessage(role, text string) Message {
	return Message{Role: role, Blocks: []Block{{Type: BlockText, Text: text}}}
}

// PlainText 拼接消息中所有文本块。
func (m Message) PlainText() string {
	var sb strings.Builder
	for _, b := range m.Blocks {
		if b.Type == BlockText && b.Text != "" {
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(b.Text)
		}
	}
	return sb.String()
}

// HasToolUse 判断消息是否包含工具调用（用于决定是否需要继续循环）。
func (m Message) HasToolUse() bool {
	for _, b := range m.Blocks {
		if b.Type == BlockToolUse {
			return true
		}
	}
	return false
}

func (m Message) ToolUses() []Block {
	var out []Block
	for _, b := range m.Blocks {
		if b.Type == BlockToolUse {
			out = append(out, b)
		}
	}
	return out
}

// Tool 是提供给模型的函数声明。
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// Chunk 是流式增量。
type Chunk struct {
	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// ToolStart 非空表示一个新的工具调用开始。
	ToolStart *ToolCallStart `json:"tool_start,omitempty"`
	// ToolArgs 是工具参数的增量 JSON 片段。
	ToolArgsDelta string `json:"tool_args_delta,omitempty"`
}

type ToolCallStart struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

// Response 是一次完整生成的结果。
type Response struct {
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
	Usage        Usage   `json:"usage"`
	// Raw 保留原始响应，便于排错。
	Raw json.RawMessage `json:"-"`
}

type Request struct {
	// Model 为空时使用客户端默认模型。
	Model       string
	System      string
	Messages    []Message
	Tools       []Tool
	Temperature float64
	MaxTokens   int
	Stop        []string
	// JSONMode 时要求模型输出合法 JSON（由适配器尽力而为）。
	JSONMode bool
	// ReasoningEffort 是推理强度：off/low/medium/high。为空表示用客户端配置。
	ReasoningEffort string
}

// RetryPolicy 控制失败重试。
//
// 语义（用户明确要求）：配置了次数与间隔后，失败就按这个间隔一直重试，
// 直到用完次数才真正报错。Interval 为 0 表示不等待（立即重试）。
type RetryPolicy struct {
	// MaxRetries 是首次之外的重试次数，0 表示不重试。
	MaxRetries int
	// Interval 是两次尝试之间的固定等待时长。
	Interval time.Duration
}

// ShouldRetry 判断这次错误还值不值得重试。
// 4xx（除了 408/409/429）是请求本身有问题，重试只会反复浪费额度。
func (p RetryPolicy) ShouldRetry(err error) bool {
	if p.MaxRetries <= 0 {
		return false
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return isRetryable(ae.Status)
	}
	return true
}

// Backoff 返回第 attempt 次重试前的等待时长（attempt 从 1 开始）。
// 约定：配置了间隔就**严格用这个间隔**，不再叠加指数退避——
// 否则用户填的 500ms 会变成 0.5s、1s、2s… 与他的预期不符。
func (p RetryPolicy) Backoff(attempt int) time.Duration {
	if p.Interval <= 0 {
		return 0
	}
	return p.Interval
}

// ModelName 返回请求指定的模型，空则回退默认值。
func (r Request) ModelName(def string) string {
	if r.Model != "" {
		return r.Model
	}
	return def
}

// Emitter 接收流式片段；返回错误会中止生成。
type Emitter func(Chunk) error

// Client 是协议无关的对话客户端。
//
// ctx 必须一路传到 HTTP 层：上层（/api/chat 的 6 分钟上限、用户点「停止」）
// 只有真的能取消请求，才不会出现「等了几十分钟、界面上什么都没有」。
type Client interface {
	Stream(ctx context.Context, req Request, emit Emitter) (*Response, error)
	Name() string
}

// APIError 表示上游返回的错误，便于上层区分 4xx/5xx。
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	body := strings.TrimSpace(e.Body)
	if len(body) > 600 {
		body = body[:600] + "…"
	}
	return fmt.Sprintf("上游返回 %d: %s", e.Status, body)
}

func isRetryable(status int) bool {
	return status == 408 || status == 409 || status == 429 || status >= 500
}
