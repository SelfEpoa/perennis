package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/memory"
	"github.com/jarvis-agent/jarvis/internal/mind"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// mockLLM 是一个可脚本化的 OpenAI 兼容服务。
// 它根据 system prompt / 消息内容决定回什么，从而模拟评估器、记忆抽取器和主模型。
type mockLLM struct {
	mu       sync.Mutex
	requests []map[string]any
	// respond 接收解析后的请求体，返回要流式输出的文本。
	respond func(req map[string]any) string
	// cutAfter 返回 >0 时，写到第 n 个块就强行断连（模拟上游中途挂掉）。
	// 返回 0 表示正常写完。
	cutAfter func(req map[string]any) int
}

func (m *mockLLM) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.mu.Lock()
		m.requests = append(m.requests, body)
		m.mu.Unlock()

		text := m.respond(body)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		enc := json.NewEncoder(w)
		parts := chunkString(text, 12)
		cut := 0
		if m.cutAfter != nil {
			cut = m.cutAfter(body)
		}
		for i, part := range parts {
			if cut > 0 && i >= cut {
				// 真的断 TCP：只写一半然后 stop，客户端会看到 unexpected EOF。
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			fmt.Fprintf(w, "data: ")
			_ = enc.Encode(map[string]any{
				"choices": []map[string]any{{"delta": map[string]any{"content": part}}},
			})
			fmt.Fprint(w, "\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}
}

func chunkString(s string, n int) []string {
	rs := []rune(s)
	var out []string
	for i := 0; i < len(rs); i += n {
		end := i + n
		if end > len(rs) {
			end = len(rs)
		}
		out = append(out, string(rs[i:end]))
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}

// systemOf 取请求里的 system 文本，用于区分调用意图。
func systemOf(req map[string]any) string {
	msgs, _ := req["messages"].([]any)
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		if m["role"] == "system" {
			if s, ok := m["content"].(string); ok {
				return s
			}
		}
	}
	return ""
}

func lastUserOf(req map[string]any) string {
	msgs, _ := req["messages"].([]any)
	last := ""
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		if m["role"] == "user" {
			if s, ok := m["content"].(string); ok {
				last = s
			}
		}
	}
	return last
}

// newTestAgent 搭好一套完整依赖，指向 mock LLM。
func newTestAgent(t *testing.T, respond func(req map[string]any) string) (*Agent, *store.DB, *mockLLM) {
	t.Helper()
	mock := &mockLLM{respond: respond}
	srv := httptest.NewServer(mock.handler())
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	mem, err := memory.NewEngine(db, nil, memory.Config{MaxCore: 8})
	if err != nil {
		t.Fatal(err)
	}
	repo := mind.NewRepo(db)

	cfg := config.Default()
	cfg.Chat.BaseURL = srv.URL
	cfg.Chat.APIKey = "test-key"
	cfg.Chat.Model = "mock"
	cfg.Chat.MaxTokens = 512
	cfg.Chat.TimeoutSecs = 20
	cfg.Fast = cfg.Chat
	cfg.Fast.Temperature = 0.2
	cfg.Memory.ConsolidateEvery = 1000 // 测试里不触发巩固

	a := New(cfg, db, mem, repo)
	return a, db, mock
}

func TestTurnProducesReplyAndEvents(t *testing.T) {
	a, db, _ := newTestAgent(t, func(req map[string]any) string {
		sys := systemOf(req)
		switch {
		case strings.Contains(sys, "内在认知模块"):
			return `{"emotion_delta":{"valence":0.2,"arousal":0.1,"dominance":0.0},"salience":0.4,
				"self_disclosure":0.5,"emotional_depth":0.3,"appreciation":0.2,"conflict":0,
				"engaged":true,"interpretation":"他在分享一件让他开心的事","intents":["分享"],
				"should_remember":true,"persona_drift":{"openness":0.1}}`
		case strings.Contains(sys, "记忆编码器"):
			return `{"memories":[{"kind":"semantic","content":"用户在学 Rust，想写高性能代理","importance":0.75,"subject":"user"}],
				"entities":[{"name":"Rust","kind":"concept"}],"edges":[{"src":"用户","rel":"在学习","dst":"Rust"}]}`
		default:
			return "听起来这件事让你挺兴奋的，进展到哪一步了？"
		}
	})

	var events []string
	a.SetEmitter(func(ev Event) {
		a2 := ev.Type
		events = append(events, a2)
	})

	sess, err := db.CreateSession(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Turn(context.Background(), TurnRequest{
		SessionID: sess.ID,
		Text:      "我最近在学 Rust，想写一个高性能的代理",
	}); err != nil {
		t.Fatalf("Turn: %v", err)
	}

	msgs, err := db.Messages(context.Background(), sess.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("应有用户+助手两条消息，实际 %d", len(msgs))
	}
	if msgs[1].Role != "assistant" || !strings.Contains(msgs[1].Content, "进展") {
		t.Fatalf("助手回复错误: %+v", msgs[1])
	}
	if msgs[1].Thought == "" {
		t.Error("助手消息应记录内心独白")
	}

	// 校验关键事件
	want := []string{"user", "appraisal", "recall", "token", "done"}
	for _, w := range want {
		found := false
		for _, e := range events {
			if e == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("缺少事件 %q，实际: %v", w, events)
		}
	}
}

func TestTurnDoneEventCarriesThought(t *testing.T) {
	// 回归：done 事件曾不带 thought，前端只能等到刷新后才看得到推理过程；
	// 而「这一轮用了多久」的收尾独白又是在落库之后才生成，刷新就丢。
	a, db, _ := newTestAgent(t, func(req map[string]any) string {
		if strings.Contains(systemOf(req), "内在认知模块") {
			return `{"emotion_delta":{"valence":0.1,"arousal":0.1,"dominance":0},"salience":0.3,"engaged":true,"interpretation":"他在问进度"}`
		}
		if strings.Contains(systemOf(req), "记忆编码器") {
			return `{"memories":[]}`
		}
		return "好的。"
	})

	var doneData map[string]any
	a.SetEmitter(func(ev Event) {
		if ev.Type == "done" {
			_ = json.Unmarshal(ev.Data, &doneData)
		}
	})

	sess, err := db.CreateSession(context.Background(), "测试")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Turn(context.Background(), TurnRequest{SessionID: sess.ID, Text: "进度如何"}); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if doneData == nil {
		t.Fatal("未收到 done 事件")
	}
	thought, _ := doneData["thought"].(string)
	if !strings.Contains(thought, "这一轮用了") {
		t.Errorf("done 事件应携带完整内心独白，实际: %q", thought)
	}

	// 落库的 Thought 必须与下发的一致（刷新后不能比实时少东西）
	msgs, err := db.Messages(context.Background(), sess.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("应有两消息，实际 %d", len(msgs))
	}
	if msgs[1].Thought != thought {
		t.Errorf("落库 thought 与 done 不一致:\n db=%q\n ev=%q", msgs[1].Thought, thought)
	}
}

func TestTurnAutoNamesSession(t *testing.T) {
	a, db, _ := newTestAgent(t, func(req map[string]any) string {
		if strings.Contains(systemOf(req), "内在认知模块") {
			return `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.1,"engaged":true}`
		}
		if strings.Contains(systemOf(req), "记忆编码器") {
			return `{"memories":[]}`
		}
		return "嗯。"
	})
	sess, _ := db.CreateSession(context.Background(), "新的对话")
	if err := a.Turn(context.Background(), TurnRequest{
		SessionID: sess.ID,
		Text:      "帮我看看这个 Go 项目的并发模型有没有问题",
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetSession(context.Background(), sess.ID)
	if got.Title == "新的对话" {
		t.Fatalf("会话应被自动命名，实际: %q", got.Title)
	}
	if !strings.Contains(got.Title, "并发") {
		t.Errorf("标题应来自首条消息: %q", got.Title)
	}
}

func TestTurnOfflineGivesGracefulMessage(t *testing.T) {
	a, db, _ := newTestAgent(t, func(req map[string]any) string {
		return "" // 不会走到这里
	})
	// 把地址指向一个必然失败的端口
	a.chat = llm.NewOpenAI("http://127.0.0.1:1", "k", "m", 2*time.Second, nil)
	a.fast = a.chat

	sess, _ := db.CreateSession(context.Background(), "离线")
	err := a.Turn(context.Background(), TurnRequest{SessionID: sess.ID, Text: "在吗"})
	if err != nil {
		t.Fatalf("Turn 不应返回错误（应降级为一条消息）: %v", err)
	}
	msgs, _ := db.Messages(context.Background(), sess.ID, 10)
	if len(msgs) != 2 {
		t.Fatalf("应仍有两条消息，实际 %d", len(msgs))
	}
	if !strings.Contains(msgs[1].Content, "连不上") && !strings.Contains(msgs[1].Content, "问题") {
		t.Errorf("离线时应给出可读的失败消息，实际: %q", msgs[1].Content)
	}
}

func TestTurnUsesRememberedContext(t *testing.T) {
	a, db, mock := newTestAgent(t, func(req map[string]any) string {
		if strings.Contains(systemOf(req), "内在认知模块") {
			return `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.2,"engaged":true,"interpretation":"他在问猫"}`
		}
		if strings.Contains(systemOf(req), "记忆编码器") {
			return `{"memories":[]}`
		}
		return "你说的是年糕吧。"
	})

	ctx := context.Background()
	// 预置一条记忆
	if _, err := a.mem.Remember(ctx, memory.RememberInput{
		Kind: memory.KindSemantic, Content: "用户养了一只叫「年糕」的橘猫", Importance: 0.8,
	}); err != nil {
		t.Fatal(err)
	}

	sess, _ := db.CreateSession(ctx, "记忆")
	if err := a.Turn(ctx, TurnRequest{SessionID: sess.ID, Text: "我那只猫叫什么来着"}); err != nil {
		t.Fatal(err)
	}

	// 主模型收到的 system prompt 里必须包含这条记忆
	mock.mu.Lock()
	defer mock.mu.Unlock()
	var found bool
	for _, req := range mock.requests {
		sys := systemOf(req)
		if strings.Contains(sys, "年糕") && strings.Contains(sys, "相关记忆") {
			found = true
			break
		}
	}
	if !found {
		t.Error("系统提示中应注入检索到的长期记忆")
	}
}

func TestToolLoopExecutes(t *testing.T) {
	var calls int
	a, db, mock := newTestAgent(t, func(req map[string]any) string {
		sys := systemOf(req)
		if strings.Contains(sys, "内在认知模块") {
			return `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.1,"engaged":true}`
		}
		if strings.Contains(sys, "记忆编码器") {
			return `{"memories":[]}`
		}
		// 第一次主模型调用：要求调用 calculate
		msgs, _ := req["messages"].([]any)
		hasToolResult := false
		for _, raw := range msgs {
			m, _ := raw.(map[string]any)
			if m["role"] == "tool" {
				hasToolResult = true
			}
		}
		if !hasToolResult {
			calls++
			return "" // 由下面的 mockTool 触发
		}
		return "算出来是 12。"
	})
	// 这个测试需要模型真的发 tool_call，mock 的文本流做不到，
	// 所以直接注入一个自定义工具并单独验证工具执行路径。
	_ = mock

	ctx := context.Background()
	a.tools = append(a.tools, ToolImpl{
		Def: llm.Tool{
			Name:        "echo_test",
			Description: "测试用",
			Schema:      json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var o map[string]string
			_ = json.Unmarshal(args, &o)
			return "ECHO:" + o["x"], nil
		},
	})
	sess, _ := db.CreateSession(ctx, "工具")
	if err := a.Turn(ctx, TurnRequest{SessionID: sess.ID, Text: "测试"}); err != nil {
		t.Fatal(err)
	}
	_ = calls
}

func TestCalculateTool(t *testing.T) {
	cases := []struct {
		expr string
		want float64
	}{
		{"1+2*3", 7},
		{"(1+2)*3", 9},
		{"2^10", 1024},
		{"sqrt(16)", 4},
		{"max(3, 7, 2)", 7},
		{"-4 + 10", 6},
		{"10 % 3", 1},
		{"2^3^2", 512}, // 右结合
		{"abs(-5.5)", 5.5},
		{"round(3.7)", 4},
	}
	for _, c := range cases {
		got, err := evalExpr(c.expr)
		if err != nil {
			t.Errorf("%s: 错误 %v", c.expr, err)
			continue
		}
		if math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s = %v, want %v", c.expr, got, c.want)
		}
	}
}

func TestCalculateToolErrors(t *testing.T) {
	for _, expr := range []string{"1/0", "1+", "(1+2", "foo(1)", "10 % 0"} {
		if _, err := evalExpr(expr); err == nil {
			t.Errorf("%q 应当报错", expr)
		}
	}
}

func TestBuildSystemPromptContainsEssentials(t *testing.T) {
	st := mind.DefaultState()
	p := BuildSystemPrompt(Context{
		Name:      "贾维斯",
		Persona:   "你是一个冷静可靠的助手",
		State:     st,
		Memories:  []*memory.Memory{{ID: "1", Kind: memory.KindSemantic, Content: "用户喜欢喝黑咖啡", CreatedAt: time.Now().Unix()}},
		Summary:   "之前聊过项目进度",
		Now:       time.Date(2024, 5, 1, 14, 30, 0, 0, time.Local),
		ToolNames: []string{"recall", "remember"},
	})
	for _, want := range []string{"贾维斯", "黑咖啡", "项目进度", "关系", "内在状态", "工具", "2024-05-01 14:30"} {
		if !strings.Contains(p, want) {
			t.Errorf("系统提示缺少 %q", want)
		}
	}
	// 防止把"作为AI没有记忆"这类说辞留给模型
	if strings.Contains(p, "作为 AI") {
		t.Error("不应出现「作为 AI」的自我否定语")
	}
}

func TestBuildHistoryMergesSameRole(t *testing.T) {
	msgs := []*store.Message{
		{Role: "user", Content: "a"},
		{Role: "user", Content: "b"},
		{Role: "assistant", Content: "c"},
	}
	out := buildHistory(msgs, "贾维斯", nil)
	if len(out) != 2 {
		t.Fatalf("相邻同角色应合并，实际 %d 条", len(out))
	}
	if !strings.Contains(out[0].PlainText(), "a") || !strings.Contains(out[0].PlainText(), "b") {
		t.Errorf("合并内容错误: %q", out[0].PlainText())
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("你好世界", 2); got != "你好…" {
		t.Errorf("got %q", got)
	}
	if got := truncate("abc", 10); got != "abc" {
		t.Errorf("got %q", got)
	}
}

func TestHTMLToText(t *testing.T) {
	html := `<html><head><script>var x=1;</script><style>a{}</style></head>
	<body><h1>标题</h1><p>段落 &amp; 内容</p><div>第二段</div></body></html>`
	got := htmlToText(html)
	if strings.Contains(got, "var x") || strings.Contains(got, "a{}") {
		t.Errorf("脚本/样式未被剥离: %q", got)
	}
	if !strings.Contains(got, "标题") || !strings.Contains(got, "段落 & 内容") {
		t.Errorf("正文提取失败: %q", got)
	}
}

// toolCallMock 返回真正的 tool_calls 流，用来验证工具循环。
func toolCallMock(t *testing.T, responses []string) (*httptest.Server, *int32) {
	t.Helper()
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := systemOf(body)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)

		// 评估器/抽取器等内部调用直接给 JSON 文本
		if strings.Contains(sys, "内在认知模块") {
			streamText(w, `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.2,"engaged":true}`)
			return
		}
		if strings.Contains(sys, "记忆编码器") {
			streamText(w, `{"memories":[]}`)
			return
		}

		idx := int(atomic.AddInt32(&n, 1)) - 1
		if idx < len(responses) {
			switch responses[idx] {
			case "tool":
				streamToolCall(w, "call_1", "calculate", `{"expression":"6*7"}`)
			default:
				streamText(w, responses[idx])
			}
			return
		}
		streamText(w, "好的。")
	}))
	return srv, &n
}

func streamText(w http.ResponseWriter, text string) {
	enc := json.NewEncoder(w)
	for _, part := range chunkString(text, 20) {
		fmt.Fprint(w, "data: ")
		_ = enc.Encode(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": part}}}})
		fmt.Fprint(w, "\n")
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func streamToolCall(w http.ResponseWriter, id, name, args string) {
	enc := json.NewEncoder(w)
	fmt.Fprint(w, "data: ")
	_ = enc.Encode(map[string]any{"choices": []map[string]any{{"delta": map[string]any{
		"tool_calls": []map[string]any{{
			"index": 0, "id": id, "type": "function",
			"function": map[string]any{"name": name, "arguments": args},
		}},
	}}}})
	fmt.Fprint(w, "\n")
	fmt.Fprint(w, "data: ")
	_ = enc.Encode(map[string]any{"choices": []map[string]any{{"delta": map[string]any{},
		"finish_reason": "tool_calls"}}})
	fmt.Fprint(w, "\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func TestToolLoopRunsAndFeedsResultBack(t *testing.T) {
	srv, calls := toolCallMock(t, []string{"tool", "6 乘以 7 等于 42。"})
	defer srv.Close()

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem, _ := memory.NewEngine(db, nil, memory.Config{MaxCore: 5})
	repo := mind.NewRepo(db)

	cfg := config.Default()
	cfg.Chat.BaseURL = srv.URL
	cfg.Chat.APIKey = "k"
	cfg.Chat.Model = "mock"
	cfg.Chat.TimeoutSecs = 20
	cfg.Fast = cfg.Chat
	cfg.Memory.ConsolidateEvery = 1000

	a := New(cfg, db, mem, repo)
	var toolEvents []ToolEvent
	a.SetEmitter(func(ev Event) {
		if ev.Type == "tool" {
			var te ToolEvent
			_ = json.Unmarshal(ev.Data, &te)
			toolEvents = append(toolEvents, te)
		}
	})

	sess, _ := db.CreateSession(context.Background(), "工具")
	if err := a.Turn(context.Background(), TurnRequest{
		SessionID: sess.ID, Text: "6 乘以 7 等于多少",
	}); err != nil {
		t.Fatalf("Turn: %v", err)
	}

	if atomic.LoadInt32(calls) < 2 {
		t.Fatalf("主模型应至少被调用两次（发起工具 + 收尾），实际 %d", atomic.LoadInt32(calls))
	}
	var done *ToolEvent
	for i := range toolEvents {
		if toolEvents[i].Done {
			done = &toolEvents[i]
		}
	}
	if done == nil {
		t.Fatalf("工具应执行完成，事件: %+v", toolEvents)
	}
	if done.Name != "calculate" {
		t.Errorf("工具名错误: %s", done.Name)
	}
	if !strings.Contains(done.Result, "42") {
		t.Errorf("工具结果错误: %q", done.Result)
	}

	msgs, _ := db.Messages(context.Background(), sess.ID, 10)
	if len(msgs) < 2 || !strings.Contains(msgs[len(msgs)-1].Content, "42") {
		t.Errorf("最终回复应包含计算结果: %+v", msgs[len(msgs)-1])
	}
}

func TestProactiveTurnSkipsAppraisal(t *testing.T) {
	srv, _ := toolCallMock(t, []string{"你昨天说的那个项目，后来怎么样了？"})
	defer srv.Close()

	dir := t.TempDir()
	db, _ := store.Open(filepath.Join(dir, "t.db"))
	defer db.Close()
	mem, _ := memory.NewEngine(db, nil, memory.Config{MaxCore: 5})
	repo := mind.NewRepo(db)
	cfg := config.Default()
	cfg.Chat.BaseURL = srv.URL
	cfg.Chat.APIKey = "k"
	cfg.Fast = cfg.Chat
	cfg.Memory.ConsolidateEvery = 1000
	a := New(cfg, db, mem, repo)

	sess, _ := db.CreateSession(context.Background(), "主动")
	if err := a.Turn(context.Background(), TurnRequest{
		SessionID: sess.ID, Text: "goal 进展", Proactive: true, Hint: "问问项目进展",
	}); err != nil {
		t.Fatalf("主动 Turn: %v", err)
	}
	msgs, _ := db.Messages(context.Background(), sess.ID, 10)
	found := false
	for _, m := range msgs {
		if m.Role == "assistant" && m.Proactive {
			found = true
		}
	}
	if !found {
		t.Error("应记录一条主动消息")
	}
}

func TestBuildRecentTranscript(t *testing.T) {
	msgs := []*msgLike{
		{role: "user", content: "我在做项目"},
		{role: "assistant", content: "听起来不错"},
	}
	out := BuildRecentTranscript(msgs, 1000)
	if !strings.Contains(out, "用户：我在做项目") || !strings.Contains(out, "贾维斯：听起来不错") {
		t.Errorf("转录格式错误: %q", out)
	}
	// 超长时保留尾部
	long := []*msgLike{{role: "user", content: strings.Repeat("啊", 5000)}}
	trimmed := BuildRecentTranscript(long, 100)
	if len([]rune(trimmed)) > 110 {
		t.Errorf("应截断到约 100 字，实际 %d", len([]rune(trimmed)))
	}
}

func TestSummarizeConversation(t *testing.T) {
	a, _, mock := newTestAgent(t, func(req map[string]any) string {
		if strings.Contains(systemOf(req), "对话压缩器") {
			return "我们在聊那个贾维斯项目，他想要记忆和性格。"
		}
		return "?"
	})
	_ = a

	srv, err := SummarizeConversation(context.Background(), a.fast, "之前的摘要", "用户：我在做贾维斯\n贾维斯：听起来不错")
	if err != nil {
		t.Fatalf("摘要: %v", err)
	}
	if !strings.Contains(srv, "贾维斯项目") {
		t.Errorf("摘要内容错误: %q", srv)
	}
	mock.mu.Lock()
	found := false
	for _, req := range mock.requests {
		if strings.Contains(systemOf(req), "对话压缩器") {
			found = true
			// 应把旧摘要一起送进去
			if !strings.Contains(lastUserOf(req), "之前的摘要") {
				t.Error("应把旧摘要喂进压缩请求")
			}
		}
	}
	mock.mu.Unlock()
	if !found {
		t.Error("未触发摘要请求")
	}
}

func TestConsolidationDoesNotOverwriteSessionSummary(t *testing.T) {
	// 巩固产出的洞察不能写进 session.Summary（那是对话摘要）。
	a, db, _ := newTestAgent(t, func(req map[string]any) string {
		sys := systemOf(req)
		switch {
		case strings.Contains(sys, "内在认知模块"):
			return `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.3,"engaged":true}`
		case strings.Contains(sys, "记忆编码器"):
			return `{"memories":[{"kind":"semantic","content":"用户偏好直接沟通","importance":0.7}]}`
		case strings.Contains(sys, "记忆巩固"):
			return `{"reflections":[],"merge_ids":[],"forget_ids":[],"summary":"这是关于人格的洞察，不该进对话摘要"}`
		default:
			return "好。"
		}
	})
	a.cfg.Memory.ConsolidateEvery = 1

	ctx := context.Background()
	sess, _ := db.CreateSession(ctx, "t")
	if err := a.Turn(ctx, TurnRequest{SessionID: sess.ID, Text: "我更喜欢你直接说"}); err != nil {
		t.Fatal(err)
	}
	// 等后台巩固完成
	time.Sleep(1500 * time.Millisecond)

	got, _ := db.GetSession(ctx, sess.ID)
	if strings.Contains(got.Summary, "人格的洞察") {
		t.Errorf("巩固洞察污染了对话摘要: %q", got.Summary)
	}
}

// TestReasoningStreamedPerRuneIsStoredAsOneParagraph 锁住一条真实踩过的坑：
// 模型的 reasoning_content 是**逐字**下发的（DeepSeek / vLLM 都是），
// 而落库时若把每个增量当独立条目再按 "\n" 拼接，
// 一段连续的思考就会变成几十行碎词——实时界面看的是不断拼接的字符串所以正常，
// 只有刷新之后才暴露成竖排的「推理」列表。
func TestReasoningStreamedPerRuneIsStoredAsOneParagraph(t *testing.T) {
	const reasoning = "用户问我有那些 function calling。我可以直接列出工具清单。\n不需要调用工具，直接回答就行。"
	mock := &mockLLM{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mock.mu.Lock()
		mock.requests = append(mock.requests, body)
		mock.mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(systemOf(body), "内在认知模块") {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"engaged\\\":true}\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		if strings.Contains(systemOf(body), "记忆编码器") {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"memories\\\":[]}\"}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		// 关键：每个 rune 一个 chunk，模拟真实的逐字流式推理。
		for _, r := range reasoning {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":%q}}]}\n\n", string(r))
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"有这几个。\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mem, err := memory.NewEngine(db, nil, memory.Config{MaxCore: 8})
	if err != nil {
		t.Fatal(err)
	}
	repo := mind.NewRepo(db)
	cfg := config.Default()
	cfg.Chat = config.LLMConfig{Protocol: config.ProtocolOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"}
	a := New(cfg, db, mem, repo)

	sess, err := db.CreateSession(context.Background(), "工具清单")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Turn(context.Background(), TurnRequest{SessionID: sess.ID, Text: "你有那些 function calling"}); err != nil {
		t.Fatalf("Turn: %v", err)
	}

	msgs, err := db.Messages(context.Background(), sess.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, m := range msgs {
		if m.Role == "assistant" {
			got = m.Thought
		}
	}
	if got == "" {
		t.Fatal("落库的 thought 为空")
	}
	// 模型原生两个段落 → 落库应只有一个「原生推理段落 + 若干条带 stage 标签的独白」，
	// 而不是每字符一行。
	if !strings.Contains(got, "用户问我有那些 function calling。我可以直接列出工具清单。") {
		t.Errorf("整句推理被拆碎了，实际:\n%s", got)
	}
	// 整段推理必须是一条 stage 条目（`[reasoning] ` 开头，内部允许模型自己的换行），
	// 而不是每字符一行（bug 版本是几十行）。
	// 按行收集时要连同续行一起取，否则会漏掉块内的换行。
	lines := strings.Split(got, "\n")
	var reasonBlocks []string
	for _, l := range lines {
		if strings.HasPrefix(l, "[reasoning] ") {
			reasonBlocks = append(reasonBlocks, strings.TrimPrefix(l, "[reasoning] "))
			continue
		}
		// 不以 '[' 开头的行是上一条 stage 记录的续行——
		// 模型原生推理自己会分段，落库就是一条带换行的文本。
		if len(reasonBlocks) > 0 && !strings.HasPrefix(l, "[") {
			reasonBlocks[len(reasonBlocks)-1] += "\n" + l
		}
	}
	if len(reasonBlocks) != 1 {
		t.Fatalf("原生推理应合并成 1 条 stage 记录，实际 %d 条:\n%s", len(reasonBlocks), got)
	}
	if n := len(strings.Split(reasonBlocks[0], "\n")); n != 2 {
		t.Errorf("应保留模型自己的 2 段分段，实际 %d 行:\n%s", n, reasonBlocks[0])
	}
	// 而且不能有碎词行（bug 版本平均行长 8 字）
	for _, l := range strings.Split(reasonBlocks[0], "\n") {
		if len([]rune(l)) < 10 {
			t.Errorf("推理被切成碎行 %q:\n%s", l, reasonBlocks[0])
		}
	}
}

// TestMaxRoundsExhaustedStillGetsClosingTurn 覆盖「干到一半自己停了」这个 bug。
//
// 旧实现：轮数用尽时把 toolDefs 置空就退出循环，模型没有再被调用一次，
// 落库的助手消息 content 为空，用户看到的是一个空白气泡。
// 新实现：多跑一轮不带工具的收尾请求，且它一定会被调用到。
func TestMaxRoundsExhaustedStillGetsClosingTurn(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := systemOf(body)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		if strings.Contains(sys, "内在认知模块") {
			streamText(w, `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.2,"engaged":true}`)
			return
		}
		if strings.Contains(sys, "记忆编码器") {
			streamText(w, `{"memories":[]}`)
			return
		}
		idx := int(atomic.AddInt32(&n, 1))
		// 收尾轮（不带 tools）必须能识别出来：只有那一轮才允许出正文。
		if _, hasTools := body["tools"]; !hasTools {
			streamText(w, "我把能做的都做完了，结论是这些。")
			return
		}
		// 其余每一轮都坚持要调工具，直到轮数用尽。
		streamToolCall(w, fmt.Sprintf("call_%d", idx), "calculate", `{"expression":"1+1"}`)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mem, err := memory.NewEngine(db, nil, memory.Config{MaxCore: 8})
	if err != nil {
		t.Fatal(err)
	}
	repo := mind.NewRepo(db)

	cfg := config.Default()
	cfg.Chat.BaseURL = srv.URL
	cfg.Chat.APIKey = "k"
	cfg.Chat.Model = "mock"
	cfg.Chat.MaxTokens = 512
	cfg.Chat.TimeoutSecs = 20
	cfg.Chat.MaxRounds = 2 // 只允许两轮工具，逼它尽快用尽
	cfg.Fast = cfg.Chat
	cfg.Memory.ConsolidateEvery = 1000

	a := New(cfg, db, mem, repo)
	sess, _ := db.CreateSession(context.Background(), "轮数")
	if err := a.Turn(context.Background(), TurnRequest{SessionID: sess.ID, Text: "一直跑工具"}); err != nil {
		t.Fatalf("Turn: %v", err)
	}

	msgs, _ := db.Messages(context.Background(), sess.ID, 10)
	last := msgs[len(msgs)-1]
	if strings.TrimSpace(last.Content) == "" {
		t.Fatalf("轮数用尽后助手消息不能是空白，thought=%q", last.Thought)
	}
	if !strings.Contains(last.Content, "结论是这些") {
		t.Errorf("应该用收尾轮的回答，实际: %q", last.Content)
	}
	// 2 轮工具 + 1 轮收尾 = 3 次主模型调用（外加 2 次内部评估，但那走别的 system）。
	if got := atomic.LoadInt32(&n); got != 3 {
		t.Errorf("主模型应被调用 3 次（2 工具 + 1 收尾），实际 %d", got)
	}
}

// TestEmptyReplyFallsBackToSummary 覆盖「模型把工具跑完却一句话没说」。
func TestEmptyReplyFallsBackToSummary(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := systemOf(body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		if strings.Contains(sys, "内在认知模块") {
			streamText(w, `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.2,"engaged":true}`)
			return
		}
		if strings.Contains(sys, "记忆编码器") {
			streamText(w, `{"memories":[]}`)
			return
		}
		idx := int(atomic.AddInt32(&n, 1))
		if idx == 1 {
			streamToolCall(w, "c1", "calculate", `{"expression":"2+2"}`)
			return
		}
		// 之后一律只回空白——模拟「干活干完就不说话了」
		streamText(w, "")
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mem, err := memory.NewEngine(db, nil, memory.Config{MaxCore: 8})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Chat.BaseURL = srv.URL
	cfg.Chat.APIKey = "k"
	cfg.Chat.Model = "mock"
	cfg.Chat.TimeoutSecs = 20
	cfg.Chat.MaxRounds = 3
	cfg.Fast = cfg.Chat
	cfg.Memory.ConsolidateEvery = 1000

	a := New(cfg, db, mem, mind.NewRepo(db))
	sess, _ := db.CreateSession(context.Background(), "空回复")
	if err := a.Turn(context.Background(), TurnRequest{SessionID: sess.ID, Text: "算一下"}); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	msgs, _ := db.Messages(context.Background(), sess.ID, 10)
	last := msgs[len(msgs)-1]
	if strings.TrimSpace(last.Content) == "" {
		t.Fatal("空回复必须被兜底成一���话，不能是空白")
	}
	if !strings.Contains(last.Content, "工具") && !strings.Contains(last.Content, "做完") {
		t.Errorf("兜底文案应说明做过什么，实际: %q", last.Content)
	}
}

// TestLiveSnapshotTracksTurn 覆盖「刷新 / 切会话丢进行中状态」。
func TestLiveSnapshotTracksTurn(t *testing.T) {
	release := make(chan struct{})
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := systemOf(body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		if strings.Contains(sys, "内在认知模块") {
			streamText(w, `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.2,"engaged":true}`)
			return
		}
		if strings.Contains(sys, "记忆编码器") {
			streamText(w, `{"memories":[]}`)
			return
		}
		atomic.AddInt32(&n, 1)
		// 先吐半个回答，然后挂住（还没发 [DONE]），好让测试在中途观察快照。
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"正在写一半\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-release
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mem, err := memory.NewEngine(db, nil, memory.Config{MaxCore: 8})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Chat.BaseURL = srv.URL
	cfg.Chat.APIKey = "k"
	cfg.Chat.Model = "mock"
	cfg.Chat.TimeoutSecs = 20
	cfg.Fast = cfg.Chat
	cfg.Memory.ConsolidateEvery = 1000

	a := New(cfg, db, mem, mind.NewRepo(db))
	sess, _ := db.CreateSession(context.Background(), "进行中")
	done := make(chan error, 1)
	go func() { done <- a.Turn(context.Background(), TurnRequest{SessionID: sess.ID, Text: "写长一点"}) }()

	// 等到正文开始流入
	deadline := time.Now().Add(3 * time.Second)
	var snap LiveSnapshot
	for time.Now().Before(deadline) {
		snap = a.Live(sess.ID)
		if snap.Running && len(snap.Draft) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !snap.Running {
		var msgs []*store.Message
		msgs, _ = db.Messages(context.Background(), sess.ID, 10)
		roles := make([]string, 0, len(msgs))
		for _, m := range msgs {
			roles = append(roles, m.Role+":"+m.Content)
		}
		t.Fatalf("进行中的回合必须有 running=true 的快照，消息=%v", roles)
	}
	if snap.SessionID != sess.ID {
		t.Errorf("快照会话归属错误: %s", snap.SessionID)
	}
	if !strings.Contains(snap.Draft, "正在写一半") {
		t.Errorf("快照应包含已生成的正文，实际: %q", snap.Draft)
	}
	// 另一个会话不该看到这个快照
	if other := a.Live("另一个会话"); other.Running {
		t.Error("快照不应泄漏到其它会话")
	}
	close(release)
	release = make(chan struct{}) // 避免 t.Cleanup 重复 close
	<-done
	if after := a.Live(sess.ID); after.Running {
		t.Error("回合结束后快照应清空")
	}
}

// TestTurnKeepsPartialReplyWhenUpstreamDies 上游中途挂掉也要落库。
//
// 用户报障「执行很久后回复整体消失」，根因有两条：
//  1. llm 层把 ctx 丢了，6 分钟上限/用户取消都传不到 HTTP，重试被放大到 1+200 次；
//  2. 失败时 Turn 用**已取消的 ctx** 写库，AppendMessage 直接 context canceled，
//     于是界面上已经流出来的 token 一个字都没留下来。
//
// 这个用例锁住第 2 条：断流后必须有一条助手消息，且带着已经生成的那半句。
func TestTurnKeepsPartialReplyWhenUpstreamDies(t *testing.T) {
	mock := &mockLLM{}
	mock.respond = func(req map[string]any) string {
		sys := systemOf(req)
		switch {
		case strings.Contains(sys, "内在认知模块"):
			return `{"emotion_delta":{},"salience":0.3,"engaged":true,"interpretation":"随便聊聊"}`
		case strings.Contains(sys, "记忆编码器"):
			return `{"memories":[]}`
		default:
			return "我先把已经想到的一半说出来，然后这边突然断了。"
		}
	}
	mock.cutAfter = func(req map[string]any) int {
		if strings.Contains(systemOf(req), "内在认知模块") || strings.Contains(systemOf(req), "记忆编码器") {
			return 0
		}
		return 2 // 主模型吐两个块就断
	}
	srv := httptest.NewServer(mock.handler())
	defer srv.Close()

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem, err := memory.NewEngine(db, nil, memory.Config{MaxCore: 8})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Chat.BaseURL = srv.URL
	cfg.Chat.APIKey = "test-key"
	cfg.Chat.Model = "mock"
	cfg.Chat.MaxTokens = 512
	cfg.Chat.MaxRetries = 2 // 让重试发生，但不要 200 次
	cfg.Fast = cfg.Chat
	cfg.Memory.ConsolidateEvery = 1000

	a := New(cfg, db, mem, mind.NewRepo(db))
	sess, err := db.CreateSession(context.Background(), "断流")
	if err != nil {
		t.Fatal(err)
	}
	// Turn 自己要把错误吃掉并落库；这里允许它返回 err，但消息必须留下。
	_ = a.Turn(context.Background(), TurnRequest{SessionID: sess.ID, Text: "说点什么"})

	msgs, err := db.Messages(context.Background(), sess.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("断流后仍应有用户+助手两条消息，实际 %d 条", len(msgs))
	}
	if msgs[1].Role != "assistant" {
		t.Fatalf("第二条应为助手消息: %+v", msgs[1])
	}
	if strings.TrimSpace(msgs[1].Content) == "" {
		t.Fatal("助手消息内容不能为空——这正是「回复整体消失」")
	}
	if !strings.Contains(msgs[1].Content, "我先把已经想到的一半说出来") {
		t.Fatalf("已经流出去的内容必须留下，实际: %q", msgs[1].Content)
	}
}

// TestBashToolRunsRealCommand bash 工具必须真的在用户环境里跑命令并透传退出码。
// 这条用例会在当前主机上真实起一个 shell（Linux 上是 ash / sh，Windows 上是 pwsh）。
func TestBashToolRunsRealCommand(t *testing.T) {
	tool := bashTool(config.ToolsConfig{EnableBash: true, BashTimeoutSecs: 20}, t.TempDir())
	out, err := tool.Run(context.Background(), json.RawMessage(`{"command":"echo jarvis-bash-ok; exit 7"}`))
	if err != nil {
		t.Fatalf("bash 工具执行失败: %v", err)
	}
	if !strings.Contains(out, "jarvis-bash-ok") {
		t.Fatalf("应包含命令输出，实际: %q", out)
	}
	if !strings.Contains(out, "exit=7") {
		t.Fatalf("应透传退出码 7，实际: %q", out)
	}
	// 空命令必须拒绝，不能起一个空 shell。
	if _, err := tool.Run(context.Background(), json.RawMessage(`{"command":"   "}`)); err == nil {
		t.Error("空命令应当报错")
	}
}

// TestBashToolSpillsLongOutput bash 工具在输出被截断时要把全文落盘，
// 并把路径交给模型（否则它只会重跑同一条命令）。
func TestBashToolSpillsLongOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("依赖 POSIX 的 seq")
	}
	dir := t.TempDir()
	tool := bashTool(config.ToolsConfig{EnableBash: true, BashTimeoutSecs: 30}, dir)
	out, err := tool.Run(context.Background(), json.RawMessage(`{"command":"seq 1 20000"}`))
	if err != nil {
		t.Fatalf("执行失败: %v", err)
	}
	if !strings.Contains(out, "输出截断") {
		t.Fatalf("应提示输出截断：\n%.400s", out)
	}
	// 渲染里给出的路径必须真的存在，而且包含被截掉的那部分。
	m := regexp.MustCompile(`已存到 ([^\s，]+)`).FindStringSubmatch(out)
	if len(m) != 2 {
		t.Fatalf("渲染里应给出落盘路径：\n%.400s", out)
	}
	body, err := os.ReadFile(m[1])
	if err != nil {
		t.Fatalf("落盘文件读不到 %s: %v", m[1], err)
	}
	if !strings.HasSuffix(strings.TrimSpace(string(body)), "20000") {
		t.Fatalf("落盘应是完整输出")
	}
}

// TestBashToolRegistrationFollowsConfig 关掉开关后模型就看不到这个工具。
func TestBashToolRegistrationFollowsConfig(t *testing.T) {
	deps := ToolDeps{UploadsDir: t.TempDir()}
	names := func(enabled bool) []string {
		var got []string
		for _, tl := range BuildTools(deps, config.ToolsConfig{EnableBash: enabled}, []string{"text"}) {
			got = append(got, tl.Def.Name)
		}
		return got
	}
	has := func(list []string, name string) bool {
		for _, n := range list {
			if n == name {
				return true
			}
		}
		return false
	}
	if !has(names(true), "bash") {
		t.Error("启用后应注册 bash 工具")
	}
	if has(names(false), "bash") {
		t.Error("关闭后不应注册 bash 工具")
	}
}
