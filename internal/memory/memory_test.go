package memory

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jarvis-agent/jarvis/internal/store"
)

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	e, err := NewEngine(db, nil, Config{MaxCore: 10, HalfLifeHours: 168, ArchiveBelow: 0.01})
	if err != nil {
		t.Fatalf("初始化引擎: %v", err)
	}
	return e
}

func TestTokenizeCJK(t *testing.T) {
	tokens := Tokenize("我喜欢用 Rust 写高性能服务")
	joined := strings.Join(tokens, "|")
	if !strings.Contains(joined, "rust") {
		t.Errorf("拉丁词未小写保留: %s", joined)
	}
	if !strings.Contains(joined, "喜欢") {
		t.Errorf("缺少中文二元组: %s", joined)
	}
	if !strings.Contains(joined, "高性") {
		t.Errorf("中文二元组切分错误: %s", joined)
	}
}

func TestBM25RanksRelevant(t *testing.T) {
	x := NewBM25()
	x.Upsert("a", "用户喜欢喝不加糖的黑咖啡")
	x.Upsert("b", "用户在做一个 Go 语言写的分布式数据库")
	x.Upsert("c", "今天的天气很好，适合出门散步")

	got := x.Search("咖啡", 3)
	if len(got) == 0 || got[0].ID != "a" {
		t.Fatalf("期望命中 a，实际: %+v", got)
	}

	got = x.Search("Go 数据库", 3)
	if len(got) == 0 || got[0].ID != "b" {
		t.Fatalf("期望命中 b，实际: %+v", got)
	}
}

func TestBM25Remove(t *testing.T) {
	x := NewBM25()
	x.Upsert("a", "苹果香蕉")
	if len(x.Search("苹果", 3)) != 1 {
		t.Fatal("应当命中")
	}
	x.Remove("a")
	if len(x.Search("苹果", 3)) != 0 {
		t.Fatal("移除后不应命中")
	}
	if x.Len() != 0 {
		t.Fatalf("长度应为 0，实际 %d", x.Len())
	}
}

func TestRRF(t *testing.T) {
	a := []Scored{{ID: "x", Score: 10}, {ID: "y", Score: 5}}
	b := []Scored{{ID: "y", Score: 0.9}, {ID: "z", Score: 0.8}}
	out := RRF([][]Scored{a, b}, 60, []float64{1, 1})
	if len(out) != 3 {
		t.Fatalf("期望 3 个结果，实际 %d", len(out))
	}
	// y 在两个列表里都出现，应当排第一
	if out[0].ID != "y" {
		t.Fatalf("RRF 融合错误，第一应为 y，实际 %s", out[0].ID)
	}
}

func TestRememberAndRetrieve(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()

	items := []string{
		"用户是后端工程师，主要写 Go，最近在做一个分布式存储项目",
		"用户喜欢喝不加糖的黑咖啡，每天早上两杯",
		"用户养了一只叫「年糕」的橘猫，对猫毛过敏但还是养了",
		"用户的女朋友叫小林，是一名牙医",
	}
	for _, it := range items {
		if _, err := e.Remember(ctx, RememberInput{Kind: KindSemantic, Content: it, Importance: 0.7}); err != nil {
			t.Fatalf("写入记忆: %v", err)
		}
	}

	got, err := e.Retrieve(ctx, Query{Text: "他喝咖啡有什么习惯", K: 3})
	if err != nil {
		t.Fatalf("检索: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("检索无结果")
	}
	if !strings.Contains(got[0].Content, "咖啡") {
		t.Fatalf("最相关结果错误: %s", got[0].Content)
	}

	got, _ = e.Retrieve(ctx, Query{Text: "猫叫什么名字", K: 3})
	if len(got) == 0 || !strings.Contains(got[0].Content, "年糕") {
		t.Fatalf("实体检索失败: %+v", got)
	}
}

func TestRetrieveFallbackRespectsKind(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	_, err := e.Remember(ctx, RememberInput{Content: "喝黑咖啡", Kind: KindSemantic, Pinned: true})
	if err != nil {
		t.Fatal(err)
	}
	goal, err := e.Remember(ctx, RememberInput{Content: "学习摄影", Kind: KindGoal})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "zzunrelated", "黑咖啡"} {
		got, err := e.Retrieve(ctx, Query{Text: query, K: 1, Kinds: []Kind{KindGoal}})
		if err != nil || len(got) != 1 || got[0].ID != goal.ID {
			t.Fatalf("检索 %q 应只返回目标类记忆: %+v, %v", query, got, err)
		}
	}
}

func TestDeduplication(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	first, err := e.Remember(ctx, RememberInput{Kind: KindSemantic, Content: "用户喜欢喝不加糖的黑咖啡"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.Remember(ctx, RememberInput{Kind: KindSemantic, Content: "用户喜欢喝不加糖的黑咖啡"})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID {
		t.Fatalf("相同内容应当合并到同一条记忆: %s vs %s", first.ID, second.ID)
	}
	if second.AccessCount < 1 {
		t.Fatalf("合并后应累加访问计数: %d", second.AccessCount)
	}
}

func TestRetentionDecay(t *testing.T) {
	e := newTestEngine(t)
	now := time.Now()

	fresh := &Memory{Importance: 0.5, UpdatedAt: now.Unix()}
	if r := e.Retention(fresh, now); r < 0.99 {
		t.Fatalf("新记忆保留率应接近 1，实际 %.3f", r)
	}

	old := &Memory{Importance: 0.3, UpdatedAt: now.Add(-30 * 24 * time.Hour).Unix()}
	if r := e.Retention(old, now); r > 0.15 {
		t.Fatalf("30 天前的低重要度记忆应大幅衰减，实际 %.3f", r)
	}

	important := &Memory{Importance: 0.95, AccessCount: 8, UpdatedAt: now.Add(-30 * 24 * time.Hour).Unix()}
	if r := e.Retention(important, now); r < 0.5 {
		t.Fatalf("高重要度+频繁访问的记忆不应快速衰减，实际 %.3f", r)
	}

	pinned := &Memory{Importance: 0.1, Pinned: true, UpdatedAt: now.Add(-365 * 24 * time.Hour).Unix()}
	if r := e.Retention(pinned, now); r < 0.9 {
		t.Fatalf("置顶记忆几乎不应衰减，实际 %.3f", r)
	}
}

func TestForgetArchives(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	m, err := e.Remember(ctx, RememberInput{Kind: KindEpisodic, Content: "一次无关紧要的对话", Importance: 0.05})
	if err != nil {
		t.Fatal(err)
	}
	// 手动把它推到很久以前
	old := time.Now().Add(-400 * 24 * time.Hour).Unix()
	_, _ = e.db.SQL().ExecContext(ctx, `UPDATE memories SET updated_at = ?, created_at = ? WHERE id = ?`, old, old, m.ID)

	n, err := e.Forget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("应归档 1 条，实际 %d", n)
	}
	got, _ := e.Get(ctx, m.ID)
	if got == nil || !got.Archived {
		t.Fatal("记忆未被归档")
	}
}

func TestDecayEmptyReturnsEmptySlice(t *testing.T) {
	// 回归：空库时 Decay 曾返回 nil Points，序列化成 JSON null，
	// 前端对 null 调 .length 直接抛错，整个应用变成黑屏。
	e := newTestEngine(t)
	rep, err := e.Decay(context.Background(), 60)
	if err != nil {
		t.Fatalf("Decay: %v", err)
	}
	if rep == nil {
		t.Fatal("Decay 不应返回 nil report")
	}
	if rep.Points == nil {
		t.Fatal("Points 不能是 nil（会被 JSON 序列化成 null，前端会崩）")
	}
	if len(rep.Points) != 0 {
		t.Fatalf("空库不应有点位，实际 %d", len(rep.Points))
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"points":null`) {
		t.Fatalf("points 不应序列化成 null: %s", raw)
	}
}

func TestGraphSpread(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	if _, err := e.Remember(ctx, RememberInput{
		Kind: KindSemantic, Content: "用户的妹妹叫小雨", Importance: 0.7,
		Entities: []string{"用户", "小雨", "妹妹"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Remember(ctx, RememberInput{
		Kind: KindSemantic, Content: "小雨在准备考研，压力很大", Importance: 0.7,
		Entities: []string{"小雨", "考研"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := e.Retrieve(ctx, Query{Text: "妹妹最近怎么样", K: 5})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range got {
		if strings.Contains(m.Content, "考研") {
			found = true
		}
	}
	if !found {
		t.Fatalf("图扩散未能带出间接关联的记忆: %+v", got)
	}
}

func TestEstimateImportance(t *testing.T) {
	hi := estimateImportance("我妈妈生病住院了，我很害怕", KindEpisodic)
	lo := estimateImportance("今天天气不错", KindEpisodic)
	if hi <= lo {
		t.Fatalf("情绪性内容应有更高重要度: hi=%.3f lo=%.3f", hi, lo)
	}
	if id := estimateImportance("我要成为更好的自己", KindIdentity); id < 0.8 {
		t.Fatalf("身份类记忆应高分，实际 %.3f", id)
	}
}

func TestHashEmbedSimilarity(t *testing.T) {
	h := NewHashEmbedder(384)
	vecs, err := h.Embed(context.Background(), []string{
		"用户喜欢黑咖啡",
		"用户喜欢黑咖啡不加糖",
		"今天要部署生产环境的数据库迁移",
	})
	if err != nil {
		t.Fatal(err)
	}
	near := store.Cosine(vecs[0], vecs[1])
	far := store.Cosine(vecs[0], vecs[2])
	if near <= far {
		t.Fatalf("语义相近的句子余弦应更高: near=%.3f far=%.3f", near, far)
	}
	if near < 0.5 {
		t.Fatalf("相近句子相似度过低: %.3f", near)
	}
}

func TestExtractEntities(t *testing.T) {
	ents := ExtractEntities("我在用 Rust 写一个叫「星图」的项目，部署在 Kubernetes 上")
	joined := strings.ToLower(strings.Join(ents, ","))
	for _, want := range []string{"rust", "星图", "kubernetes"} {
		if !strings.Contains(joined, strings.ToLower(want)) {
			t.Errorf("缺少实体 %q，实际: %v", want, ents)
		}
	}
}

// TestLinkRelatedBuildsLinksInHashMode 哈希向量模式下也必须建链。
//
// 回归：linkRelated 的阈值原本硬编码 0.78（按真实 embedding 校准）。
// 没配 embedding 时走内置哈希向量，相似度整体低一个量级（真实库里
// 3081 个两两相似度的中位数只有 0.069），于是 82 条记忆只连出 3 条链接——
// 界面上「知识实体 75 / 记忆链接 3」这种明显不合理的数字就是这么来的。
//
// 这个测试锁住「哈希模式下相似内容能连起来」，退回去就会 FAIL。
func TestLinkRelatedBuildsLinksInHashMode(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	if !e.usingHashEmbedder {
		t.Skip("这个环境配了真实 embedding，哈希模式分支不适用")
	}

	// 三条讲同一件事的记忆 + 一条无关的
	items := []string{
		"用户在做一个分布式存储项目，用 Go 写的，最近在调一致性哈希",
		"用户的分布式存储项目卡在一致性哈希的虚拟节点分配上",
		"他那个 Go 写的分布式存储项目要用一致性哈希做分片",
		"用户养了一只叫年糕的橘猫",
	}
	var ids []string
	for _, it := range items {
		m, err := e.Remember(ctx, RememberInput{Kind: KindSemantic, Content: it, Importance: 0.6})
		if err != nil {
			t.Fatalf("写入: %v", err)
		}
		ids = append(ids, m.ID)
	}
	// linkRelated 是后台 goroutine，等它写完
	deadline := time.Now().Add(3 * time.Second)
	var links int
	for time.Now().Before(deadline) {
		_ = e.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_links`).Scan(&links)
		if links > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if links == 0 {
		t.Fatalf("哈希向量模式下一条链接都没建起来（阈值仍然按真实模型校准？）")
	}

	// 建出来的链接必须落在「分布式存储」那三条之间，而不是把猫也连进去
	rows, err := e.db.SQL().QueryContext(ctx, `SELECT a, b FROM memory_links`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	catID := ids[3]
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			t.Fatal(err)
		}
		if a == catID || b == catID {
			t.Fatalf("无关的记忆（猫）被连进了存储项目的链里: %s-%s", a, b)
		}
	}
}

// TestRebuildLinksIsIdempotent 历史链接补建必须只跑一次。
//
// 它在进程启动时被调用（main.go），如果不幂等，每次重启都会往
// memory_links 里重复 INSERT，链接权重与计数会虚高。
func TestRebuildLinksIsIdempotent(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	for _, it := range []string{
		"用户在做一个分布式存储项目，用 Go 写的，最近在调一致性哈希",
		"用户的分布式存储项目卡在一致性哈希的虚拟节点分配上",
	} {
		if _, err := e.Remember(ctx, RememberInput{Kind: KindSemantic, Content: it}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond) // 等 linkRelated 后台跑完

	count := func() int {
		var n int
		_ = e.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_links`).Scan(&n)
		return n
	}
	before := count()
	// 第一次调用会补建，第二次必须直接返回 0
	if _, err := e.RebuildLinks(ctx); err != nil {
		t.Fatal(err)
	}
	mid := count()
	added, err := e.RebuildLinks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if added != 0 {
		t.Errorf("第二次补建应当返回 0，实际 %d", added)
	}
	if count() != mid {
		t.Errorf("重复调用改变了链接数：%d → %d", mid, count())
	}
	if mid < before {
		t.Errorf("补建后链接反而变少了：%d → %d", before, mid)
	}
}

// 关系图只渲染「两个端点都在 entities 表里」的边，所以 AddEdge 必须自己
// 补端点。否则模型抽出的三元组里只要有名字从未作为实体被提及，
// 那条边就永远只存在于表里、界面上看不到（真实库：edges 99、显示 96）。
func TestAddEdgeCreatesMissingEndpoints(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()

	m, err := e.Remember(ctx, RememberInput{
		Kind: KindSemantic, Content: "用户提到最近情绪低落，来源是一次项目上线失败",
		Importance: 0.6, Entities: []string{"用户"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// dst「情绪低落事件」是模型现编的名字，从未出现在 entities 里。
	if err := e.AddEdge(ctx, "用户", "经历", "情绪低落事件", m.ID); err != nil {
		t.Fatal(err)
	}

	has := func(name string) bool {
		var n int
		_ = e.db.SQL().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM entities WHERE name = ?`, name).Scan(&n)
		return n == 1
	}
	if !has("用户") || !has("情绪低落事件") {
		t.Fatalf("AddEdge 未补齐端点：用户=%v 情绪低落事件=%v", has("用户"), has("情绪低落事件"))
	}

	// 端点补进来之后，GraphData 必须能渲染这条边。
	g, err := e.GraphData(ctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ed := range g.Edges {
		if ed.Source == "用户" && ed.Target == "情绪低落事件" {
			found = true
		}
	}
	if !found {
		t.Fatalf("GraphData 丢了边：nodes=%d edges=%d", len(g.Nodes), len(g.Edges))
	}

	// 端点是以 mentions=0 插入的：它不是「被提及」的实体，不该虚增提及次数。
	var mentions int
	_ = e.db.SQL().QueryRowContext(ctx,
		`SELECT mentions FROM entities WHERE name = '情绪低落事件'`).Scan(&mentions)
	if mentions != 0 {
		t.Fatalf("端点实体的 mentions 应为 0，实际 %d", mentions)
	}
}

// RepairEdgeEntities 补历史数据，且只能补一次。
func TestRepairEdgeEntitiesIsIdempotent(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	if err := e.AddEdge(ctx, "甲", "认识", "乙", "m1"); err != nil {
		t.Fatal(err)
	}
	// 模拟历史数据：把端点从实体表里删掉（老版本的库就是这样）。
	if _, err := e.db.SQL().ExecContext(ctx,
		`DELETE FROM entities WHERE name IN ('甲','乙')`); err != nil {
		t.Fatal(err)
	}
	n, err := e.RepairEdgeEntities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("应补回 2 个端点，实际 %d", n)
	}
	again, err := e.RepairEdgeEntities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("第二次应返回 0（kv 标记幂等），实际 %d", again)
	}
	g, _ := e.GraphData(ctx, 200)
	if len(g.Edges) != 1 {
		t.Fatalf("修完之后关系图应有 1 条边，实际 %d", len(g.Edges))
	}
}
