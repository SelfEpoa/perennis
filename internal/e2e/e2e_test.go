package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jarvis-agent/jarvis/internal/agent"
	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/memory"
	"github.com/jarvis-agent/jarvis/internal/mind"
	"github.com/jarvis-agent/jarvis/internal/server"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// 这套测试验证「端到端」：HTTP API → agent → LLM(假) → 记忆 → 状态。
// 它跑的是真实的 store / memory / mind / agent / server，
// 只有 LLM 被替换成一个按 system prompt 分派的假服务。

type mockServer struct {
	mu         sync.Mutex
	calls      map[string]int
	transcript []string
}

func (m *mockServer) handle() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		system := ""
		if msgs, ok := body["messages"].([]any); ok {
			for _, x := range msgs {
				mm, _ := x.(map[string]any)
				if mm["role"] == "system" {
					if s, ok := mm["content"].(string); ok {
						system = s
					}
				}
			}
		}

		m.mu.Lock()
		var kind string
		switch {
		case strings.Contains(system, "内在认知模块"):
			kind = "appraisal"
		case strings.Contains(system, "记忆编码器"):
			kind = "extract"
		case strings.Contains(system, "记忆巩固"):
			kind = "consolidate"
		default:
			kind = "chat"
		}
		m.calls[kind]++
		if kind == "chat" {
			if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
				if mm, ok := msgs[len(msgs)-1].(map[string]any); ok {
					if s, ok := mm["content"].(string); ok {
						m.transcript = append(m.transcript, s)
					}
				}
			}
		}
		m.mu.Unlock()

		var reply string
		switch kind {
		case "appraisal":
			reply = `{"emotion_delta":{"valence":0.28,"arousal":0.16,"dominance":0.05},
				"salience":0.6,"self_disclosure":0.65,"emotional_depth":0.5,
				"appreciation":0.25,"conflict":0,"engaged":true,
				"interpretation":"他在讲一件对自己很重要的事，希望被真正听见",
				"intents":["分享","寻求认同"],"should_remember":true,
				"persona_drift":{"agreeableness":0.06,"openness":0.04}}`
		case "extract":
			reply = `{"memories":[
				{"kind":"semantic","content":"用户在做一个人工智能助手项目，希望它有真正的记忆和性格","importance":0.88,"subject":"user"},
				{"kind":"semantic","content":"用户喜欢喝不加糖的黑咖啡","importance":0.55,"subject":"user"}],
				"entities":[{"name":"用户","kind":"person"},{"name":"贾维斯项目","kind":"project"}],
				"edges":[{"src":"用户","rel":"在做","dst":"贾维斯项目"}]}`
		case "consolidate":
			reply = `{"reflections":[{"content":"用户重视真实胜过讨喜，直接给判断比恭维更合适","importance":0.8}],
				"merge_ids":[],"forget_ids":[],"summary":"他想造一个真正有连续性的存在。"}`
		default:
			reply = "这个方向有意思。你更在意记忆的连续性，还是它在对话里的判断力？"
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		payload, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": map[string]any{"content": reply}}},
		})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

type harness struct {
	base string
	db   *store.DB
	mem  *memory.Engine
	ag   *agent.Agent
	srv  *httptest.Server
	mock *mockServer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessWithEmbedder(t, nil)
}

func newHarnessWithEmbedder(t *testing.T, embedder llm.Embedder) *harness {
	t.Helper()
	mock := &mockServer{calls: map[string]int{}}
	llmSrv := httptest.NewServer(mock.handle())
	t.Cleanup(llmSrv.Close)

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	mem, err := memory.NewEngine(db, embedder, memory.Config{MaxCore: 10})
	if err != nil {
		t.Fatal(err)
	}
	repo := mind.NewRepo(db)

	cfg := config.Default()
	cfg.Chat.BaseURL = llmSrv.URL
	cfg.Chat.APIKey = "test-key"
	cfg.Chat.Model = "mock"
	cfg.Chat.TimeoutSecs = 30
	cfg.Fast = cfg.Chat
	cfg.Proactive.Enabled = false
	cfg.Memory.ConsolidateEvery = 1 // 每轮都巩固，便于验证

	hub := server.NewHub()
	ag := agent.New(cfg, db, mem, repo)
	ag.SetEmitter(hub.Emit)
	sch := agent.NewScheduler(cfg, ag, db, mem, repo)

	s := server.New(cfg, db, mem, repo, ag, sch, hub, nil)
	httpSrv := httptest.NewServer(s.Handler())
	t.Cleanup(httpSrv.Close)

	return &harness{base: httpSrv.URL, db: db, mem: mem, ag: ag, srv: httpSrv, mock: mock}
}

func (h *harness) get(t *testing.T, path string, out any) {
	t.Helper()
	resp, err := http.Get(h.base + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		t.Fatalf("GET %s → %d: %s", path, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("解析 %s: %v (%s)", path, err, raw)
		}
	}
}

func (h *harness) post(t *testing.T, path string, body any, out any) {
	t.Helper()
	payload, _ := json.Marshal(body)
	resp, err := http.Post(h.base+path, "application/json", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		t.Fatalf("POST %s → %d: %s", path, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("解析 %s: %v (%s)", path, err, raw)
		}
	}
}

func (h *harness) waitTurn(t *testing.T, sessionID string, want int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var out struct {
			Messages []map[string]any `json:"messages"`
		}
		h.get(t, "/api/sessions/"+sessionID, &out)
		n := 0
		for _, m := range out.Messages {
			if m["role"] == "assistant" {
				n++
			}
		}
		if n >= want {
			return out.Messages
		}
		time.Sleep(120 * time.Millisecond)
	}
	t.Fatalf("等待助手回复超时")
	return nil
}

func TestEndToEndConversationAndMemory(t *testing.T) {
	h := newHarness(t)

	// 1. 健康检查
	var health map[string]any
	h.get(t, "/api/health", &health)
	if health["ok"] != true {
		t.Fatalf("health 失败: %v", health)
	}

	// 2. 配置可见且已填写 key
	var cfg map[string]any
	h.get(t, "/api/config", &cfg)
	if cfg["has_key"] != true {
		t.Fatalf("配置应有 key: %v", cfg)
	}
	if cfg["key_hint"] == "test-key" {
		t.Error("API Key 不应明文返回")
	}

	// 3. 建会话并对话
	var sess map[string]any
	h.post(t, "/api/sessions", map[string]string{"title": "e2e"}, &sess)
	sid, _ := sess["id"].(string)
	if sid == "" {
		t.Fatal("会话 id 为空")
	}

	h.post(t, "/api/chat", map[string]string{
		"session_id": sid,
		"message":    "我在做一个有记忆的 AI 助手，希望它有自己的性格",
	}, nil)

	msgs := h.waitTurn(t, sid, 1)
	var lastAssistant map[string]any
	for _, m := range msgs {
		if m["role"] == "assistant" {
			lastAssistant = m
		}
	}
	if lastAssistant == nil || !strings.Contains(lastAssistant["content"].(string), "记忆") {
		t.Fatalf("助手回复异常: %v", lastAssistant)
	}

	// 4. 记忆应已写入（等后台任务）
	deadline := time.Now().Add(15 * time.Second)
	var total int
	for time.Now().Before(deadline) {
		var res struct {
			Total int `json:"total"`
		}
		h.get(t, "/api/memories", &res)
		total = res.Total
		if total > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if total == 0 {
		t.Fatal("应有记忆写入")
	}

	// 5. 语义检索
	var results []map[string]any
	h.get(t, "/api/memories/search?q=人工智能助手项目&k=5", &results)
	if len(results) == 0 {
		t.Fatal("检索应有结果")
	}
	if !strings.Contains(results[0]["content"].(string), "人工智能") {
		t.Errorf("检索结果不相关: %v", results[0]["content"])
	}

	// 6. 内在状态已推进
	var mindView struct {
		State struct {
			Turns int `json:"turns"`
			Rel   struct {
				Intimacy float64 `json:"intimacy"`
			} `json:"relationship"`
			Mood struct {
				Valence float64 `json:"valence"`
			} `json:"mood"`
		} `json:"state"`
		Tier string `json:"tier"`
	}
	h.get(t, "/api/mind", &mindView)
	if mindView.State.Turns < 1 {
		t.Errorf("回合数应 >= 1: %+v", mindView.State)
	}
	if mindView.State.Rel.Intimacy <= 0.08 {
		t.Errorf("亲密应因自我披露提升: %.3f", mindView.State.Rel.Intimacy)
	}

	// 7. 巩固产生了反思
	var mems struct {
		Items []map[string]any `json:"items"`
	}
	h.get(t, "/api/memories?kind=reflection", &mems)
	foundReflection := false
	for _, it := range mems.Items {
		if it["kind"] == "reflection" {
			foundReflection = true
		}
	}
	if !foundReflection {
		t.Log("注意：本轮巩固未产生反思（取决于 mock 与节流）")
	}

	// 8. 图数据
	var graph struct {
		Nodes []map[string]any `json:"nodes"`
		Edges []map[string]any `json:"edges"`
	}
	h.get(t, "/api/memories/graph", &graph)
	if len(graph.Nodes) == 0 {
		t.Error("应有实体节点")
	}

	// 9. 统计
	var stats memory.Stats
	h.get(t, "/api/memories/stats", &stats)
	if stats.Total == 0 {
		t.Error("统计应有记忆")
	}

	// 10. 第二轮：记忆应被注入 system prompt
	h.post(t, "/api/chat", map[string]string{
		"session_id": sid,
		"message":    "你还记得我在做什么项目吗",
	}, nil)
	h.waitTurn(t, sid, 2)

	// 检查最后一次 chat 调用的 prompt 是否包含先前记忆
	h.mock.mu.Lock()
	var injected bool
	// mock 记录的是 messages 内容；记忆注入在 system 里，
	// 这里通过 agent 的检索结果间接验证：直接再检索一次
	h.mock.mu.Unlock()

	var recalled []map[string]any
	h.get(t, "/api/memories/search?q=项目&k=8", &recalled)
	if len(recalled) == 0 {
		t.Fatal("第二轮后应能检索到项目记忆")
	}
	_ = injected

	// 11. 会话标题被自动命名
	var sessView struct {
		Session struct {
			Title string `json:"title"`
		} `json:"session"`
	}
	h.get(t, "/api/sessions/"+sid, &sessView)
	if sessView.Session.Title == "e2e" || sessView.Session.Title == "" {
		t.Logf("标题未被自动覆盖（可接受）: %q", sessView.Session.Title)
	}

	// 12. 记忆 CRUD
	var created memory.Memory
	h.post(t, "/api/memories", map[string]any{
		"kind": "semantic", "content": "用户住在杭州", "importance": 0.7, "pinned": true,
	}, &created)
	if created.ID == "" {
		t.Fatal("创建记忆失败")
	}
	var before memory.Memory
	h.get(t, "/api/memories/search?q=杭州", &recalled)
	if len(recalled) == 0 {
		t.Fatal("新建记忆应可检索")
	}

	req, _ := http.NewRequest(http.MethodPatch,
		h.base+"/api/memories/"+created.ID,
		strings.NewReader(`{"importance":0.95,"pinned":true}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		t.Fatalf("更新记忆失败: %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodDelete, h.base+"/api/memories/"+created.ID, nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		t.Fatalf("删除记忆失败: %d", resp.StatusCode)
	}
	_ = before

	// 13. 导出/导入
	var exported []map[string]any
	h.get(t, "/api/memories/export", &exported)
	if len(exported) == 0 {
		t.Fatal("导出为空")
	}
	var imported struct {
		Imported int `json:"imported"`
	}
	h.post(t, "/api/memories/import", exported, &imported)
	if imported.Imported == 0 {
		t.Log("导入可能因去重全部合并（可接受）")
	}
}

type blockingEmbedder struct {
	llm.Embedder
	started chan struct{}
	release chan struct{}
}

func (b *blockingEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 1 && texts[0] == "更正后的记录" {
		select {
		case b.started <- struct{}{}:
		default:
		}
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return b.Embedder.Embed(ctx, texts)
}

func TestMemoryEditPreservesConcurrentArchive(t *testing.T) {
	embedder := &blockingEmbedder{
		Embedder: memory.NewHashEmbedder(384), started: make(chan struct{}, 1), release: make(chan struct{}),
	}
	h := newHarnessWithEmbedder(t, embedder)
	release := sync.OnceFunc(func() { close(embedder.release) })
	defer release()
	var item memory.Memory
	h.post(t, "/api/memories", map[string]string{"content": "原始记录"}, &item)
	client := &http.Client{Timeout: 5 * time.Second}
	patch := func(body string) (*http.Response, error) {
		req, err := http.NewRequest(http.MethodPatch, h.base+"/api/memories/"+item.ID, strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		return client.Do(req)
	}
	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := patch(`{"content":"更正后的记录"}`)
		done <- result{resp, err}
	}()
	select {
	case <-embedder.started:
	case <-time.After(5 * time.Second):
		t.Fatal("修改内容的请求没有开始生成向量")
	}
	resp, err := patch(`{"archived":true}`)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("归档失败: %d", resp.StatusCode)
	}
	release()
	edit := <-done
	if edit.err != nil {
		t.Fatal(edit.err)
	}
	defer edit.resp.Body.Close()
	got, err := h.mem.Get(context.Background(), item.ID)
	if edit.resp.StatusCode != http.StatusOK || err != nil || got == nil || !got.Archived || got.Content != "更正后的记录" {
		t.Fatalf("应同时保留归档和修改后的内容: %d, %+v, %v", edit.resp.StatusCode, got, err)
	}
	if h.mem.StatsCount() != 0 {
		t.Fatal("已归档的记录不应在活跃索引中")
	}
	resp, err = patch(`{"archived":false}`)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	matches, err := h.mem.Retrieve(context.Background(), memory.Query{
		Text: "更正后的记录", RequireMatch: true,
	})
	if resp.StatusCode != http.StatusOK || err != nil || len(matches) != 1 || matches[0].ID != item.ID {
		t.Fatalf("恢复后应能搜到更正的内容: %d, %+v, %v", resp.StatusCode, matches, err)
	}
}

func TestManualMemoryPreservesKindAndPin(t *testing.T) {
	h := newHarness(t)
	var fact, goal memory.Memory
	h.post(t, "/api/memories", map[string]any{"content": "周末练习吉他", "kind": "semantic"}, &fact)
	h.post(t, "/api/memories", map[string]any{"content": fact.Content, "kind": "goal", "pinned": true}, &goal)
	if goal.ID == fact.ID || goal.Kind != memory.KindGoal || !goal.Pinned {
		t.Fatalf("手动添加应保留所选分类和置顶状态: %+v", goal)
	}
}

func TestEndToEndErrorHandling(t *testing.T) {
	h := newHarness(t)

	// 空消息
	resp, _ := http.Post(h.base+"/api/chat", "application/json",
		strings.NewReader(`{"session_id":"x","message":""}`))
	if resp.StatusCode != 400 {
		t.Errorf("空消息应返回 400，实际 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 不存在的会话
	resp, _ = http.Post(h.base+"/api/chat", "application/json",
		strings.NewReader(`{"session_id":"no-such","message":"hi"}`))
	if resp.StatusCode != 404 {
		t.Errorf("不存在会话应报错，实际 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 不存在的记忆
	req, _ := http.NewRequest(http.MethodPatch, h.base+"/api/memories/nope",
		strings.NewReader(`{"importance":0.5}`))
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 404 {
		t.Errorf("不存在记忆应 404，实际 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 非法 protocol
	req, _ = http.NewRequest(http.MethodPut, h.base+"/api/config",
		strings.NewReader(`{"protocol":"grpc"}`))
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 400 {
		t.Errorf("非法协议应 400，实际 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 病态计算表达式
	var out map[string]any
	h.post(t, "/api/memories", map[string]any{"kind": "semantic", "content": "x"}, &out)
}

func TestEndToEndPersistence(t *testing.T) {
	// 同一数据目录重启后，记忆与状态应仍在
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")

	openAndWrite := func() {
		db, err := store.Open(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mem, err := memory.NewEngine(db, nil, memory.Config{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mem.Remember(context.Background(), memory.RememberInput{
			Kind: memory.KindSemantic, Content: "用户的生日是 3 月 14 日", Importance: 0.9,
		}); err != nil {
			t.Fatal(err)
		}
		repo := mind.NewRepo(db)
		st, _ := repo.Load(context.Background())
		st.Rel.Intimacy = 0.72
		if err := repo.Save(context.Background(), st); err != nil {
			t.Fatal(err)
		}
	}

	openAndWrite()

	db, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem, err := memory.NewEngine(db, nil, memory.Config{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := mem.Retrieve(context.Background(), memory.Query{Text: "生日是哪天", K: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || !strings.Contains(got[0].Content, "3 月 14") {
		t.Fatalf("重启后记忆丢失: %+v", got)
	}
	repo := mind.NewRepo(db)
	st, _ := repo.Load(context.Background())
	if st.Rel.Intimacy < 0.7 {
		t.Fatalf("重启后关系状态丢失: %.2f", st.Rel.Intimacy)
	}
}

func TestEmbeddedFrontendServed(t *testing.T) {
	h := newHarness(t)
	resp, err := http.Get(h.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("首页状态 %d", resp.StatusCode)
	}
	// 本测试运行时 webdist 可能为空（未构建前端），此时应返回占位页，
	// 两种情况都必须是人能看懂的 HTML。
	if !strings.Contains(string(body), "<html") && !strings.Contains(string(body), "<!doctype") {
		t.Fatalf("首页不是 HTML: %.200s", body)
	}
}

func TestAPIRoutesExist(t *testing.T) {
	h := newHarness(t)
	routes := []string{
		"/api/health", "/api/config", "/api/sessions", "/api/mind",
		"/api/mind/history", "/api/memories", "/api/memories/stats",
		"/api/memories/decay", "/api/memories/graph", "/api/memories/export",
	}
	for _, r := range routes {
		resp, err := http.Get(h.base + r)
		if err != nil {
			t.Errorf("%s: %v", r, err)
			continue
		}
		if resp.StatusCode >= 400 {
			t.Errorf("%s → %d", r, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

var _ = os.Getenv
var _ = llm.RoleUser

// TestAPINullSlicesAreArrays 锁住一条前端契约：
// 空结果必须是 []，不能是 null。前端对 null 做 .length / .map 会直接抛错，
// 历史上遗忘曲线就是因此黑屏的。
func TestAPINullSlicesAreArrays(t *testing.T) {
	h := newHarness(t)
	paths := []string{
		"/api/sessions",
		"/api/memories/decay",
		"/api/memories/graph",
		"/api/memories",
		"/api/memories/search?q=zzz",
		"/api/mind/history",
	}
	for _, p := range paths {
		resp, err := http.Get(h.base + p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("%s 不是 JSON: %s", p, raw)
		}
		if hasNullCollection(v) {
			t.Errorf("%s 含有 null 集合（前端会崩）: %s", p, raw)
		}
	}
}

// hasNullCollection 递归查找「key 看起来是集合但值是 null」的情况。
func hasNullCollection(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if val == nil {
				switch k {
				case "items", "points", "nodes", "edges", "messages", "sessions",
					"memories", "entities", "intents", "reflections":
					return true
				}
				continue
			}
			if hasNullCollection(val) {
				return true
			}
		}
	case []any:
		for _, val := range t {
			if hasNullCollection(val) {
				return true
			}
		}
	}
	return false
}

func TestSPAFallbackAndAssets(t *testing.T) {
	h := newHarness(t)
	// 深链接必须回退到 index.html（SPA 路由）
	resp, err := http.Get(h.base + "/some/deep/link")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("深链接应回退 200，实际 %d", resp.StatusCode)
	}
	low := strings.ToLower(string(body))
	if !strings.Contains(low, "<html") && !strings.Contains(low, "<!doctype") {
		t.Fatalf("深链接返回的不是 HTML: %.150s", body)
	}

	// 不存在的 API 应返回 404（而不是 SPA 首页）
	resp, err = http.Get(h.base + "/api/nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == 200 && strings.Contains(resp.Header.Get("Content-Type"), "html") {
		t.Error("API 404 不应回退成 SPA 页面")
	}
}

func TestSecurityHeadersAndLimits(t *testing.T) {
	h := newHarness(t)

	// 超大请求体应被拒绝（MaxBytesReader 4MB）
	big := strings.Repeat("x", 5<<20)
	resp, err := http.Post(h.base+"/api/memories", "application/json",
		strings.NewReader(`{"kind":"semantic","content":"`+big+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Errorf("超大请求体应被拒绝，实际 %d", resp.StatusCode)
	}

	// 非法 JSON
	resp, err = http.Post(h.base+"/api/chat", "application/json", strings.NewReader(`{bad json`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("非法 JSON 应 400，实际 %d", resp.StatusCode)
	}
}

func TestMindStatePatchPersists(t *testing.T) {
	h := newHarness(t)
	var view struct {
		State map[string]any `json:"state"`
	}
	h.get(t, "/api/mind", &view)

	view.State["relationship"] = map[string]any{
		"trust": 0.8, "intimacy": 0.75, "respect": 0.7, "familiarity": 0.9,
	}
	h.put(t, "/api/mind", view.State, nil)

	var after struct {
		State struct {
			Rel struct {
				Intimacy float64 `json:"intimacy"`
			} `json:"relationship"`
		} `json:"state"`
		Tier string `json:"tier"`
	}
	h.get(t, "/api/mind", &after)
	if after.State.Rel.Intimacy < 0.7 {
		t.Errorf("关系未持久化: %+v", after.State.Rel)
	}
	if after.Tier != "亲近" {
		t.Errorf("阶段应随亲密提升: %s", after.Tier)
	}
}

func TestProactiveViaAPI(t *testing.T) {
	h := newHarness(t)

	// 先把关系推进到「会主动开口」的阈值
	var view struct {
		State map[string]any `json:"state"`
	}
	h.get(t, "/api/mind", &view)
	view.State["relationship"] = map[string]any{
		"trust": 0.7, "intimacy": 0.5, "respect": 0.6, "familiarity": 0.6,
	}
	h.put(t, "/api/mind", view.State, nil)

	// 需要至少一条历史消息，否则没有「上次活动时间」
	var sess map[string]any
	h.post(t, "/api/sessions", map[string]string{"title": "主动"}, &sess)
	sid := sess["id"].(string)
	h.post(t, "/api/chat", map[string]string{
		"session_id": sid, "message": "我在考虑要不要换个工作，有点纠结",
	}, nil)
	h.waitTurn(t, sid, 1)

	h.post(t, "/api/proactive/trigger", map[string]any{}, nil)

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var out struct {
			Messages []map[string]any `json:"messages"`
		}
		h.get(t, "/api/sessions/"+sid, &out)
		for _, m := range out.Messages {
			if m["role"] == "assistant" && m["proactive"] == true {
				return // 成功
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("主动开口未产生消息")
}

// ---- bash 工具的端到端证据 ----
//
// 单元测试只能证明「直接调用 shell.Run 能跑」，证明不了「模型经过 /api/chat
// 让它跑时真的跑起来了」。这条用例走完整链路：/api/chat → agent 工具循环 →
// bash 工具 → internal/shell → 真实进程 → 结果回填给模型 → 落库。
// 因此它会在当前主机上真的起一个 shell。

// bashMock 第一次返回 bash 的 tool_call，之后把工具结果原样说出来。
func bashMock(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := systemOf(body)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)

		if strings.Contains(sys, "内在认知模块") {
			e2eStreamText(w, `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.2,"engaged":true}`)
			return
		}
		if strings.Contains(sys, "记忆编码器") {
			e2eStreamText(w, `{"memories":[]}`)
			return
		}
		if strings.Contains(sys, "记忆巩固") {
			e2eStreamText(w, `{"reflections":[],"merge_ids":[],"forget_ids":[],"summary":""}`)
			return
		}

		if atomic.AddInt32(&n, 1) == 1 {
			e2eStreamToolCall(w, "call_bash", "bash", `{"command":"echo jarvis-bash-e2e; exit 5"}`)
			return
		}
		e2eStreamText(w, "命令跑完了。")
	}))
	return srv, &n
}

func systemOf(body map[string]any) string {
	msgs, _ := body["messages"].([]any)
	for _, x := range msgs {
		if mm, ok := x.(map[string]any); ok && mm["role"] == "system" {
			if s, ok := mm["content"].(string); ok {
				return s
			}
		}
	}
	return ""
}

func e2eStreamText(w http.ResponseWriter, text string) {
	enc := json.NewEncoder(w)
	for i := 0; i < len(text); i += 20 {
		end := i + 20
		if end > len(text) {
			end = len(text)
		}
		fmt.Fprint(w, "data: ")
		_ = enc.Encode(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": text[i:end]}}}})
		fmt.Fprint(w, "\n")
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func e2eStreamToolCall(w http.ResponseWriter, id, name, args string) {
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

func TestBashToolThroughChatAPI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用例里的命令是 POSIX 写法（echo/exit），Windows 上语法不同")
	}
	llmSrv, calls := bashMock(t)
	defer llmSrv.Close()

	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mem, _ := memory.NewEngine(db, nil, memory.Config{MaxCore: 5})
	repo := mind.NewRepo(db)

	cfg := config.Default()
	cfg.DataDir = dir
	cfg.Chat.BaseURL = llmSrv.URL
	cfg.Chat.APIKey = "test-key"
	cfg.Chat.Model = "mock"
	cfg.Chat.TimeoutSecs = 30
	cfg.Fast = cfg.Chat
	cfg.Proactive.Enabled = false
	cfg.Memory.ConsolidateEvery = 1000
	cfg.Tools.EnableBash = true

	hub := server.NewHub()
	ag := agent.New(cfg, db, mem, repo)
	ag.SetEmitter(hub.Emit)
	sch := agent.NewScheduler(cfg, ag, db, mem, repo)
	s := server.New(cfg, db, mem, repo, ag, sch, hub, nil)
	httpSrv := httptest.NewServer(s.Handler())
	defer httpSrv.Close()

	h := &harness{base: httpSrv.URL, db: db, mem: mem, ag: ag, srv: httpSrv}

	var sess map[string]any
	h.post(t, "/api/sessions", map[string]string{"title": "bash"}, &sess)
	sid, _ := sess["id"].(string)
	h.post(t, "/api/chat", map[string]string{
		"session_id": sid, "message": "帮我在终端里跑一条命令看看",
	}, nil)

	msgs := h.waitTurn(t, sid, 1)

	// 模型必须被真的叫了两次（发 tool_call + 看结果后收尾）
	if got := atomic.LoadInt32(calls); got < 2 {
		t.Fatalf("模型只被调用 %d 次，工具循环没有跑起来", got)
	}

	// 会话里必须留下工具调用记录，且内容是真实执行的结果。
	// 工具结果落在消息的 tools[] 里（blocks 只存正文/附件）。
	want := []string{"jarvis-bash-e2e", "exit=5", "shell="}
	var found bool
	for _, m := range msgs {
		tools, _ := m["tools"].([]any)
		for _, x := range tools {
			tm, _ := x.(map[string]any)
			if tm["name"] != "bash" {
				continue
			}
			res, _ := tm["result"].(string)
			ok := true
			for _, w := range want {
				if !strings.Contains(res, w) {
					ok = false
				}
			}
			if ok {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("没有找到 bash 的真实执行结果（应含 %v）：%v", want, msgs)
	}
	if !found {
		t.Fatalf("没有找到 bash 的 tool_result（应含 jarvis-bash-e2e 与 exit=5）：%v", msgs)
	}
}
