package llm

import (
	"encoding/json"
	"fmt"
	"strings"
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

	// image
	ImageURL string `json:"image_url,omitempty"`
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
type Client interface {
	Stream(req Request, emit Emitter) (*Response, error)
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
