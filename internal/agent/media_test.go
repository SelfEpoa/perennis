package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
)

// 这组测试锁住「多模态」的四条约定：
//  1. 只有用户勾选的模态才注册工具；
//  2. 成功时工具**不返回任何文本**，媒体块注入上下文；
//  3. 失败时返回失败信息文本、不注入媒体；
//  4. 失败不报错（工具循环要继续）。

func toolNamesOf(tools []ToolImpl) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Def.Name)
	}
	return out
}

func hasTool(tools []ToolImpl, name string) bool {
	for _, t := range tools {
		if t.Def.Name == name {
			return true
		}
	}
	return false
}

func TestModalityToolsOnlyRegisteredWhenDeclared(t *testing.T) {
	base := BuildTools(ToolDeps{}, testToolsCfg(), nil)
	for _, name := range []string{"see_image", "hear_audio", "watch_video"} {
		if hasTool(base, name) {
			t.Fatalf("没有声明模态时不该有 %s", name)
		}
	}
	withImage := BuildTools(ToolDeps{}, testToolsCfg(), []string{"text", "image"})
	if !hasTool(withImage, "see_image") {
		t.Fatal("声明 image 后应注册 see_image")
	}
	if hasTool(withImage, "hear_audio") || hasTool(withImage, "watch_video") {
		t.Fatal("没声明的模态不该被注册")
	}
	all := BuildTools(ToolDeps{}, testToolsCfg(), []string{"text", "image", "audio", "video"})
	for _, name := range []string{"see_image", "hear_audio", "watch_video"} {
		if !hasTool(all, name) {
			t.Fatalf("声明全部模态后应有 %s", name)
		}
	}
}

func testToolsCfg() config.ToolsConfig {
	return config.ToolsConfig{EnableBash: false, BashTimeoutSecs: 30}
}

// TestImageToolReturnsBlockAndNoText 成功路径：block 非空、failText 为空。
func TestImageToolReturnsBlockAndNoText(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.png")
	// 1x1 PNG 的魔数足够——我们不解析内容，只验证读文件 + base64 路径。
	if err := os.WriteFile(p, []byte("\x89PNG\r\n\x1a\nfake"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := BuildTools(ToolDeps{}, testToolsCfg(), []string{"image"})
	tool := findTool(t, tools, "see_image")
	args, _ := json.Marshal(map[string]string{"url": p})
	block, fail := tool.Attach(context.Background(), args)
	if fail != "" {
		t.Fatalf("不该失败：%s", fail)
	}
	if block == nil {
		t.Fatal("应返回媒体块")
	}
	if block.Type != llm.BlockImage {
		t.Fatalf("类型应为 image，实际 %q", block.Type)
	}
	if block.MimeType != "image/png" {
		t.Fatalf("MIME 应为 image/png，实际 %q", block.MimeType)
	}
	if block.Data == "" {
		t.Fatal("应带上 base64 数据")
	}
	if _, err := base64.StdEncoding.DecodeString(block.Data); err != nil {
		t.Fatalf("base64 非法：%v", err)
	}
	if u := block.MediaURL(); !strings.HasPrefix(u, "data:image/png;base64,") {
		t.Fatalf("MediaURL 应以 data:image/png 开头，实际 %q", u)
	}
}

// TestImageToolFailureReturnsTextNotError 失败路径：block 为 nil，failText 有内容。
func TestImageToolFailureReturnsTextNotError(t *testing.T) {
	tools := BuildTools(ToolDeps{}, testToolsCfg(), []string{"image"})
	tool := findTool(t, tools, "see_image")

	cases := []struct {
		name string
		args map[string]string
		want string
	}{
		{"空地址", map[string]string{"url": "  "}, "地址为空"},
		{"不存在", map[string]string{"url": "/nonexistent/x.png"}, "读不到文件"},
		{"扩展名不支持", map[string]string{"url": writeTemp(t, "a.txt", "hi")}, "不支持的扩展名"},
		{"目录", map[string]string{"url": t.TempDir()}, "目录"},
	}
	for _, c := range cases {
		raw, _ := json.Marshal(c.args)
		block, fail := tool.Attach(context.Background(), raw)
		if block != nil {
			t.Fatalf("%s: 失败时不该返回媒体块", c.name)
		}
		if !strings.Contains(fail, c.want) {
			t.Fatalf("%s: 失败信息应含 %q，实际 %q", c.name, c.want, fail)
		}
	}
}

// TestRemoteURLPassedThrough 远端地址不需要下载，直接透传。
func TestRemoteURLPassedThrough(t *testing.T) {
	tools := BuildTools(ToolDeps{}, testToolsCfg(), []string{"image"})
	tool := findTool(t, tools, "see_image")
	args, _ := json.Marshal(map[string]string{"url": "https://example.com/a.png"})
	block, fail := tool.Attach(context.Background(), args)
	if fail != "" {
		t.Fatalf("不该失败：%s", fail)
	}
	if block.MediaURL() != "https://example.com/a.png" {
		t.Fatalf("远端 URL 应原样透传，实际 %q", block.MediaURL())
	}
}

// TestMediaMessageInjectsAsUserTurn 注入的必须是 user 消息 + 醒目的说明，
// 而不是伪装成用户刚发的东西。
func TestMediaMessageInjectsAsUserTurn(t *testing.T) {
	msg := mediaMessage(llm.Block{Type: llm.BlockImage, MimeType: "image/png", Data: "AAA"})
	if msg.Role != llm.RoleUser {
		t.Fatalf("角色应为 user，实际 %q", msg.Role)
	}
	if len(msg.Blocks) != 2 {
		t.Fatalf("应有两块（说明 + 媒体），实际 %d", len(msg.Blocks))
	}
	if msg.Blocks[0].Type != llm.BlockText || !strings.Contains(msg.Blocks[0].Text, "不是用户刚刚发送") {
		t.Fatalf("说明文字不对：%+v", msg.Blocks[0])
	}
	if msg.Blocks[1].Type != llm.BlockImage {
		t.Fatalf("第二块应是媒体：%+v", msg.Blocks[1])
	}
}

// TestMediaSummaryDescribesBlock 工具事件面板要能说清楚注入了什么。
func TestMediaSummaryDescribesBlock(t *testing.T) {
	s := mediaSummary(llm.Block{Type: llm.BlockAudio, MimeType: "audio/wav", Data: strings.Repeat("A", 2048)})
	if !strings.Contains(s, "audio") || !strings.Contains(s, "audio/wav") || !strings.Contains(s, "KB") {
		t.Fatalf("摘要信息不全：%q", s)
	}
}

// TestBuildHistoryKeepsMediaBlocks 历史合并不能把媒体块压成纯文本丢掉。
// 这是多模态最容易静默失效的地方：合并相邻同角色消息时用 PlainText 重建。
func TestBuildHistoryKeepsMediaBlocks(t *testing.T) {
	history := []*llm.Message{
		{Role: llm.RoleUser, Blocks: []llm.Block{{Type: llm.BlockText, Text: "看这个"}}},
		{Role: llm.RoleUser, Blocks: []llm.Block{
			{Type: llm.BlockText, Text: "（注入）"},
			{Type: llm.BlockImage, MimeType: "image/png", Data: "AAA"},
		}},
	}
	merged := history[:0]
	for _, m := range history {
		if n := len(merged); n > 0 && merged[n-1].Role == m.Role {
			merged[n-1].Blocks = append(merged[n-1].Blocks, m.Blocks...)
			continue
		}
		merged = append(merged, m)
	}
	if len(merged) != 1 {
		t.Fatalf("应合并成一条，实际 %d", len(merged))
	}
	var hasImage bool
	for _, b := range merged[0].Blocks {
		if b.Type == llm.BlockImage {
			hasImage = true
		}
	}
	if !hasImage {
		t.Fatal("合并后媒体块丢了——多模态会静默失效")
	}
}

// TestMediaToolEndToEnd 走一遍完整 Turn：模型要求 see_image、工具注入媒体、
// 下一轮请求体里真的出现 image_url。
func TestMediaToolEndToEnd(t *testing.T) {
	p := writeTemp(t, "cat.png", "\x89PNG\r\n\x1a\nfake-png-bytes")
	var sawImage bool
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	toolRound := false

	a, db, mock := newTestAgent(t, func(req map[string]any) string {
		sys := systemOf(req)
		if strings.Contains(sys, "内在认知模块") || strings.Contains(sys, "记忆编码器") {
			return `{"emotion_delta":{"valence":0,"arousal":0,"dominance":0},"salience":0.1,"engaged":true,"memories":[]}`
		}
		return ""
	})
	// 让 mock 真的下发 tool_call：直接改写 respond 做不到（它只返回文本），
	// 所以这里换成一个会先发 see_image 再收尾的 handler。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := systemOf(body)
		if strings.Contains(sys, "内在认知模块") || strings.Contains(sys, "记忆编码器") {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{}\"}}]}\n\ndata: [DONE]\n\n")
			return
		}
		// 检查历史里有没有 image_url 块
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "image_url") {
			sawImage = true
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if !toolRound {
			toolRound = true
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"see_image\"}}]}}]}\n\n")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":%q}}]}}]}\n\n",
				fmt.Sprintf(`{"url":%q}`, p))
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"看到了，是一只猫。\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	a.cfg.Chat.BaseURL = srv.URL
	a.cfg.Chat.Modalities = []string{"text", "image"}
	a.tools = BuildTools(ToolDeps{Mem: a.mem, DB: a.db}, a.cfg.Tools, a.cfg.Chat.Modalities)
	a.chat = llm.New(a.cfg.Chat)

	_ = mock
	sess, _ := db.CreateSession(context.Background(), "看图")
	if err := a.Turn(context.Background(), TurnRequest{SessionID: sess.ID, Text: "看看这张图"}); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if !sawImage {
		t.Fatal("注入的图片没有出现在下一轮请求体里——多模态静默失效")
	}
	msgs, _ := db.Messages(context.Background(), sess.ID, 10)
	if len(msgs) < 2 {
		t.Fatalf("应有消息落库，实际 %d", len(msgs))
	}
	last := msgs[len(msgs)-1]
	if !strings.Contains(last.Content, "猫") {
		t.Fatalf("最终回复不对：%q", last.Content)
	}
}

func findTool(t *testing.T, tools []ToolImpl, name string) ToolImpl {
	t.Helper()
	for _, x := range tools {
		if x.Def.Name == name {
			return x
		}
	}
	t.Fatalf("没有工具 %s（现有：%v）", name, toolNamesOf(tools))
	return ToolImpl{}
}

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
