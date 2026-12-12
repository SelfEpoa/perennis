package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestRetryPolicyNoRetryByDefault 默认（0 次）必须只发一次请求。
func TestRetryPolicyNoRetryByDefault(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "m", 5*time.Second, nil)
	_, err := c.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil)
	if err == nil {
		t.Fatal("应报错")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("默认不重试，应只请求 1 次，实际 %d", got)
	}
}

// TestRetryPolicyRetriesUpToConfigured 配置了 3 次就要真的失败 4 次才放弃。
func TestRetryPolicyRetriesUpToConfigured(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"error":"unavailable"}`))
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "m", 5*time.Second, nil)
	c.Retry = RetryPolicy{MaxRetries: 3}
	_, err := c.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil)
	if err == nil {
		t.Fatal("应报错")
	}
	if got := atomic.LoadInt32(&hits); got != 4 {
		t.Fatalf("1 次 + 3 次重试 = 4 次，实际 %d", got)
	}
	if !strings.Contains(err.Error(), "重试") {
		t.Fatalf("错误信息应说明重试过：%v", err)
	}
}

// TestRetryPolicyStopsOnNonRetryable4xx 401 这种不要重试——重试只是白烧额度。
func TestRetryPolicyStopsOnNonRetryable4xx(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":"bad key"}`))
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "m", 5*time.Second, nil)
	c.Retry = RetryPolicy{MaxRetries: 5}
	if _, err := c.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil); err == nil {
		t.Fatal("应报错")
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("401 不应重试，实际请求 %d 次", got)
	}
}

// TestRetryIntervalIsHonoured 配置了间隔就要按间隔等，而不是指数退避。
func TestRetryIntervalIsHonoured(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(502)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "m", 5*time.Second, nil)
	c.Retry = RetryPolicy{MaxRetries: 2, Interval: 300 * time.Millisecond}
	start := time.Now()
	if _, err := c.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil); err == nil {
		t.Fatal("应报错")
	}
	elapsed := time.Since(start)
	// 2 次重试 × 300ms ≈ 600ms，留足上下浮动
	if elapsed < 550*time.Millisecond {
		t.Fatalf("间隔没生效，只用了 %v", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("间隔用太久了：%v", elapsed)
	}
}

// TestReasoningEffortSentOnWire 推理强度必须真的发到请求体里。
func TestReasoningEffortSentOnWire(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if v, ok := body["reasoning_effort"]; ok {
			got, _ = v.(string)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "m", 5*time.Second, nil)
	c.Reasoning = "high"
	if _, err := c.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil); err != nil {
		t.Fatal(err)
	}
	if got != "high" {
		t.Fatalf("请求体里 reasoning_effort = %q，期望 high", got)
	}

	// off 时不能带这个字段（很多非推理模型收到会 400）
	got = "sentinel"
	c2 := NewOpenAI(srv.URL, "k", "m", 5*time.Second, nil)
	if _, err := c2.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil); err != nil {
		t.Fatal(err)
	}
	if got == "high" {
		t.Fatal("off 时不应发送 reasoning_effort")
	}
}

// TestAnthropicThinkingBudget Anthropic 的推理强度映射到 thinking.budget_tokens，
// 并且开启 thinking 时必须让出 temperature（官方限制）。
func TestAnthropicThinkingBudget(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer srv.Close()

	c := NewAnthropic(srv.URL, "k", "m", 5*time.Second, nil)
	c.Reasoning = "medium"
	if _, err := c.Stream(context.Background(), Request{Messages: []Message{TextMessage(RoleUser, "hi")}, Temperature: 0.7}, nil); err != nil {
		t.Fatal(err)
	}
	th, ok := body["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("请求体里没有 thinking：%v", body)
	}
	if th["type"] != "enabled" {
		t.Fatalf("thinking.type = %v", th["type"])
	}
	budget, _ := th["budget_tokens"].(float64)
	if budget < 1024 {
		t.Fatalf("budget 太小：%v", budget)
	}
	if _, has := body["temperature"]; has {
		t.Fatal("开启 thinking 时不能发 temperature")
	}
}

// TestAnthropicBudgetClampedBelowMaxTokens budget 必须小于 max_tokens，否则上游 400。
func TestAnthropicBudgetClampedBelowMaxTokens(t *testing.T) {
	c := NewAnthropic("http://x", "k", "m", time.Second, nil)
	c.Reasoning = "high"
	if b := c.reasoningBudget("", 2048); b >= 2048 {
		t.Fatalf("budget %d 应小于 max_tokens 2048", b)
	}
	if b := c.reasoningBudget("", 512); b != 0 {
		t.Fatalf("max_tokens 太小时应放弃 thinking，实际 %d", b)
	}
}

// TestRetryPolicyShouldRetry 分类逻辑的单元覆盖。
func TestRetryPolicyShouldRetry(t *testing.T) {
	p := RetryPolicy{MaxRetries: 1}
	cases := []struct {
		err  error
		want bool
	}{
		{&APIError{Status: 500}, true},
		{&APIError{Status: 429}, true},
		{&APIError{Status: 408}, true},
		{&APIError{Status: 400}, false},
		{&APIError{Status: 401}, false},
		{&APIError{Status: 422}, false},
		{errors.New("dial tcp: timeout"), true},
		{fmt.Errorf("wrapped: %w", &APIError{Status: 404}), false},
	}
	for _, c := range cases {
		if got := p.ShouldRetry(c.err); got != c.want {
			t.Fatalf("%v: got %v want %v", c.err, got, c.want)
		}
	}
	if (RetryPolicy{MaxRetries: 0}).ShouldRetry(&APIError{Status: 500}) {
		t.Fatal("MaxRetries=0 时不该重试")
	}
}

// TestBackoffUsesFixedInterval 用户填的是固定间隔，不是指数退避。
func TestBackoffUsesFixedInterval(t *testing.T) {
	p := RetryPolicy{MaxRetries: 5, Interval: 200 * time.Millisecond}
	for i := 1; i <= 5; i++ {
		if got := p.Backoff(i); got != 200*time.Millisecond {
			t.Fatalf("第 %d 次退避 = %v，应为固定 200ms", i, got)
		}
	}
	if (RetryPolicy{MaxRetries: 5}).Backoff(3) != 0 {
		t.Fatal("间隔为 0 时应立即重试")
	}
}

// ---------- Anthropic 思考旋钮 ----------

// TestThinkingConfigSeparatesBudgetAndEffort 确认预算与 effort 是两个独立旋钮：
// 同一个强度下可以只改其中一个，另一个保持推导值。
func TestThinkingConfigSeparatesBudgetAndEffort(t *testing.T) {
	cases := []struct {
		name       string
		c          *AnthropicClient
		level      string
		maxTokens  int
		wantType   string
		wantBudget int
		wantEffort string
	}{
		{
			name:       "强度 high 推导出 8192 预算 + high effort",
			c:          &AnthropicClient{},
			level:      "high",
			maxTokens:  20000,
			wantType:   "enabled",
			wantBudget: 8192,
			wantEffort: "high",
		},
		{
			name:       "显式预算覆盖推导值，effort 仍跟强度",
			c:          &AnthropicClient{ThinkingBudget: 20000},
			level:      "low",
			maxTokens:  40000,
			wantType:   "enabled",
			wantBudget: 20000,
			wantEffort: "low",
		},
		{
			name:       "显式 effort 覆盖推导值，预算仍跟强度",
			c:          &AnthropicClient{Effort: "max"},
			level:      "low",
			maxTokens:  20000,
			wantType:   "enabled",
			wantBudget: 2048,
			wantEffort: "max",
		},
		{
			name:       "adaptive 模式：不预算，但可以带 effort",
			c:          &AnthropicClient{ThinkingMode: "adaptive", Effort: "xhigh"},
			level:      "high",
			maxTokens:  20000,
			wantType:   "adaptive",
			wantBudget: 0,
			wantEffort: "xhigh",
		},
		{
			name:       "disabled 模式：显式关闭，不带 effort",
			c:          &AnthropicClient{ThinkingMode: "disabled"},
			level:      "high",
			maxTokens:  20000,
			wantType:   "disabled",
			wantBudget: 0,
			wantEffort: "",
		},
		{
			name:      "关闭强度：什么都不发",
			c:         &AnthropicClient{},
			level:     "",
			maxTokens: 20000,
			wantType:  "",
		},
		{
			name:       "max_tokens 装不下预算时收窄但不低于 1024",
			c:          &AnthropicClient{},
			level:      "max",
			maxTokens:  4000,
			wantType:   "enabled",
			wantBudget: 3488,
			wantEffort: "max",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			th, oc := tc.c.thinkingConfig(tc.level, tc.maxTokens)
			gotType, gotBudget, gotEffort := "", 0, ""
			if th != nil {
				gotType, gotBudget = th.Type, th.BudgetTokens
			}
			if oc != nil {
				gotEffort = oc.Effort
			}
			if gotType != tc.wantType {
				t.Errorf("type: 期望 %q，实际 %q", tc.wantType, gotType)
			}
			if gotBudget != tc.wantBudget {
				t.Errorf("budget: 期望 %d，实际 %d", tc.wantBudget, gotBudget)
			}
			if gotEffort != tc.wantEffort {
				t.Errorf("effort: 期望 %q，实际 %q", tc.wantEffort, gotEffort)
			}
		})
	}
}

// TestOpenAIRejectsAnthropicOnlyLevels 确认 OpenAI 协议不会把 adaptive /
// between_tools 发出去（那会让端点 400，且界面上看不出问题）。
func TestOpenAIRejectsAnthropicOnlyLevels(t *testing.T) {
	c := &OpenAIClient{}
	for _, lvl := range []string{"adaptive", "between_tools"} {
		if got := c.reasoning(lvl); got != "" {
			t.Errorf("%s 不应被发到 OpenAI，实际 %q", lvl, got)
		}
	}
	for _, lvl := range []string{"minimal", "xhigh", "max"} {
		if got := c.reasoning(lvl); got != lvl {
			t.Errorf("%s 应被原样发送，实际 %q", lvl, got)
		}
	}
}

// TestRetryLoopHonoursContextCancellation 上层取消后必须立刻停手。
//
// 这是「跑了很久、回复整体消失」的两个根因之一：以前 do() 用
// context.Background() 建请求，6 分钟上限与用户点停止根本传不到 HTTP 层，
// 配上 max_retries=200 就变成无限重试。
func TestRetryLoopHonoursContextCancellation(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"error":"unavailable"}`))
	}))
	defer srv.Close()

	c := NewOpenAI(srv.URL, "k", "m", 5*time.Second, nil)
	c.Retry = RetryPolicy{MaxRetries: 200, Interval: 10 * time.Millisecond}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Stream(ctx, Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil)
	if err == nil {
		t.Fatal("ctx 到期后应当报错")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("取消没有立刻生效，用了 %v", elapsed)
	}
	if got := atomic.LoadInt32(&hits); got > 30 {
		t.Fatalf("取消后还在猛跑，实际请求 %d 次", got)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("错误里应能识别出超时，实际: %v", err)
	}
}

// TestStreamAbortsInFlightRequest 请求发出后取消，必须马上返回，不等上游。
func TestStreamAbortsInFlightRequest(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() { close(release); srv.Close() }()

	c := NewOpenAI(srv.URL, "k", "m", 30*time.Second, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.Stream(ctx, Request{Messages: []Message{TextMessage(RoleUser, "hi")}}, nil); err == nil {
		t.Fatal("应当因为 ctx 超时返回错误")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("请求没有被 ctx 打断，用了 %v", elapsed)
	}
}
