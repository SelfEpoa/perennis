package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sseHandler(chunks []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		for _, c := range chunks {
			fmt.Fprintf(w, "data: %s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}
}

func TestOpenAIStreamText(t *testing.T) {
	srv := httptest.NewServer(sseHandler([]string{
		`{"choices":[{"delta":{"role":"assistant"}}]}`,
		`{"choices":[{"delta":{"content":"你好"}}]}`,
		`{"choices":[{"delta":{"content":"，世界"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`,
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "test-model", 10*time.Second, nil)
	var sb strings.Builder
	resp, err := c.Stream(context.Background(), Request{
		Messages: []Message{TextMessage(RoleUser, "hi")},
	}, func(ch Chunk) error {
		sb.WriteString(ch.Text)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if sb.String() != "你好，世界" {
		t.Fatalf("流式文本错误: %q", sb.String())
	}
	if resp.Message.PlainText() != "你好，世界" {
		t.Fatalf("最终消息错误: %q", resp.Message.PlainText())
	}
	if resp.Usage.CompletionTokens != 3 {
		t.Fatalf("usage 错误: %+v", resp.Usage)
	}
}

func TestOpenAIStreamToolCalls(t *testing.T) {
	srv := httptest.NewServer(sseHandler([]string{
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"北京\"}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "m", 10*time.Second, nil)
	var starts []string
	resp, err := c.Stream(context.Background(), Request{
		Messages: []Message{TextMessage(RoleUser, "北京天气")},
		Tools: []Tool{{
			Name: "get_weather", Description: "查天气",
			Schema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
		}},
	}, func(ch Chunk) error {
		if ch.ToolStart != nil {
			starts = append(starts, ch.ToolStart.Name)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if len(starts) != 1 || starts[0] != "get_weather" {
		t.Fatalf("工具开始事件错误: %v", starts)
	}
	if !resp.Message.HasToolUse() {
		t.Fatal("应包含 tool_use")
	}
	uses := resp.Message.ToolUses()
	if len(uses) != 1 {
		t.Fatalf("工具调用数量错误: %d", len(uses))
	}
	if uses[0].ToolName != "get_weather" {
		t.Fatalf("工具名错误: %s", uses[0].ToolName)
	}
	if string(uses[0].Input) != `{"city":"北京"}` {
		t.Fatalf("工具参数拼接错误: %s", uses[0].Input)
	}
}

func TestOpenAINonStreamFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"完整回复"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":4}}`)
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "m", 10*time.Second, nil)
	var sb strings.Builder
	resp, err := c.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}},
		func(ch Chunk) error { sb.WriteString(ch.Text); return nil })
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if sb.String() != "完整回复" {
		t.Fatalf("非流式回退失败: %q", sb.String())
	}
	if resp.Message.PlainText() != "完整回复" {
		t.Fatalf("消息错误: %q", resp.Message.PlainText())
	}
}

func TestOpenAIErrorIsNotRetried(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(401)
		io.WriteString(w, `{"error":"invalid api key"}`)
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "bad", "m", 5*time.Second, nil)
	_, err := c.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil)
	if err == nil {
		t.Fatal("应当返回错误")
	}
	if hits != 1 {
		t.Fatalf("401 不应重试，实际请求 %d 次", hits)
	}
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Status != 401 {
		t.Fatalf("错误类型错误: %T %v", err, err)
	}
}

func TestAnthropicStreamText(t *testing.T) {
	srv := httptest.NewServer(sseHandler([]string{
		`{"type":"message_start","message":{"usage":{"input_tokens":8,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"收到"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"了"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
	}))
	defer srv.Close()

	c := NewAnthropic(srv.URL, "k", "claude", 10*time.Second, nil)
	var sb strings.Builder
	resp, err := c.Stream(context.Background(), Request{
		System:   "you are helpful",
		Messages: []Message{TextMessage(RoleUser, "hi")},
	}, func(ch Chunk) error {
		sb.WriteString(ch.Text)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if sb.String() != "收到了" {
		t.Fatalf("文本错误: %q", sb.String())
	}
	if resp.Usage.PromptTokens != 8 {
		t.Fatalf("input tokens 错误: %+v", resp.Usage)
	}
}

func TestAnthropicToolUse(t *testing.T) {
	srv := httptest.NewServer(sseHandler([]string{
		`{"type":"message_start","message":{"usage":{"input_tokens":10}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"run"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"cmd\":"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"ls\"}"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
	}))
	defer srv.Close()

	c := NewAnthropic(srv.URL, "k", "claude", 10*time.Second, nil)
	resp, err := c.Stream(context.Background(), Request{
		Messages: []Message{TextMessage(RoleUser, "list files")},
		Tools:    []Tool{{Name: "run", Description: "run cmd", Schema: json.RawMessage(`{"type":"object"}`)}},
	}, nil)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	uses := resp.Message.ToolUses()
	if len(uses) != 1 || uses[0].ToolName != "run" {
		t.Fatalf("工具解析错误: %+v", uses)
	}
	if string(uses[0].Input) != `{"cmd":"ls"}` {
		t.Fatalf("参数错误: %s", uses[0].Input)
	}
}

func TestAnthropicURLComposition(t *testing.T) {
	cases := map[string]string{
		"https://api.anthropic.com":       "https://api.anthropic.com/v1/messages",
		"https://api.anthropic.com/v1":    "https://api.anthropic.com/v1/messages",
		"https://gw.example.com/messages": "https://gw.example.com/messages",
	}
	for in, want := range cases {
		c := NewAnthropic(in, "k", "m", 0, nil)
		got := c.BaseURL
		if strings.HasSuffix(got, "/messages") {
			// 已包含
		} else if strings.HasSuffix(got, "/v1") {
			got += "/messages"
		} else {
			got += "/v1/messages"
		}
		if got != want {
			t.Errorf("base=%s: got %s want %s", in, got, want)
		}
	}
}

func TestExtractJSON(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"a":1}`, `{"a":1}`},
		{"```json\n{\"a\":1}\n```", `{"a":1}`},
		{"好的，结果如下：\n```json\n{\"memories\":[]}\n```\n希望有帮助", `{"memories":[]}`},
		{`前面废话 {"a":{"b":[1,2]}} 后面废话`, `{"a":{"b":[1,2]}}`},
		{`[1,2,3]`, `[1,2,3]`},
	}
	for _, c := range cases {
		got := extractJSON(c.in)
		if got != c.want {
			t.Errorf("extractJSON(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestToAnMessagesMergesToolResults(t *testing.T) {
	msgs := []Message{
		TextMessage(RoleUser, "帮我查两件事"),
		{Role: RoleAssistant, Blocks: []Block{
			{Type: BlockText, Text: "好的"},
			{Type: BlockToolUse, ToolUseID: "a", ToolName: "t1", Input: json.RawMessage(`{}`)},
			{Type: BlockToolUse, ToolUseID: "b", ToolName: "t2", Input: json.RawMessage(`{}`)},
		}},
		{Role: RoleTool, Blocks: []Block{
			{Type: BlockToolResult, ResultFor: "a", Text: "结果A"},
			{Type: BlockToolResult, ResultFor: "b", Text: "结果B"},
		}},
	}
	got := toAnMessages(msgs)
	// 工具结果必须合并进同一条 user 消息
	if len(got) != 3 {
		t.Fatalf("消息数量错误: %d", len(got))
	}
	last := got[len(got)-1]
	if last.Role != "user" {
		t.Fatalf("tool_result 必须放在 user 消息里, got %s", last.Role)
	}
	if len(last.Content) != 2 {
		t.Fatalf("两条工具结果应合并, got %d 块", len(last.Content))
	}
}

func TestToOAMessages(t *testing.T) {
	msgs := []Message{
		TextMessage(RoleUser, "hi"),
		{Role: RoleAssistant, Blocks: []Block{
			{Type: BlockText, Text: "调用工具"},
			{Type: BlockToolUse, ToolUseID: "c1", ToolName: "f", Input: json.RawMessage(`{"x":1}`)},
		}},
		{Role: RoleTool, Blocks: []Block{{Type: BlockToolResult, ResultFor: "c1", Text: "done"}}},
	}
	got := toOAMessages("sys", msgs)
	if len(got) != 4 {
		t.Fatalf("消息数量错误: %d", len(got))
	}
	if got[0].Role != "system" {
		t.Fatal("首条应为 system")
	}
	if got[2].Role != "assistant" || len(got[2].ToolCalls) != 1 {
		t.Fatalf("assistant 工具调用错误: %+v", got[2])
	}
	if got[3].Role != "tool" || got[3].ToolCallID != "c1" {
		t.Fatalf("tool 消息错误: %+v", got[3])
	}
}
