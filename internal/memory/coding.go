package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// estimateImportance 是纯启发式打分，作为模型打分的兜底，
// 也用于模型不可用时保持系统可运行。
func estimateImportance(content string, kind Kind) float64 {
	score := 0.35
	switch kind {
	case KindIdentity:
		score = 0.9
	case KindReflect:
		score = 0.7
	case KindGoal:
		score = 0.75
	case KindSemantic:
		score = 0.6
	case KindProcedural:
		score = 0.55
	case KindEpisodic:
		score = 0.45
	}
	runes := []rune(content)
	if len(runes) > 60 {
		score += 0.05
	}
	// 情绪词与个人信息密度
	emotional := []string{"喜欢", "讨厌", "害怕", "难过", "开心", "讨厌", "焦虑", "崩溃", "爱",
		"担心", "后悔", "梦想", "生日", "家人", "妈妈", "爸爸", "女朋友", "男朋友", "妻子", "丈夫",
		"love", "hate", "afraid", "dream", "birthday", "family", "died", "died"}
	for _, w := range emotional {
		if strings.Contains(strings.ToLower(content), w) {
			score += 0.08
		}
	}
	// 时间/数量类事实通常更值得记
	for _, w := range []string{"每天", "每周", "总是", "从不", "第一次", "最后一次", "计划", "决定"} {
		if strings.Contains(content, w) {
			score += 0.04
		}
	}
	// 第一人称自述
	if strings.Contains(content, "我") || strings.Contains(strings.ToLower(content), " i ") {
		score += 0.03
	}
	return math.Min(1, score)
}

// EmotionalWeight 让情绪强度也参与重要性。
func EmotionalWeight(score float64) float64 { return math.Min(1, math.Max(0, score)) }

// ExtractResult 是模型抽取的记忆条目。
type ExtractResult struct {
	Memories []ExtractedMemory `json:"memories"`
	Entities []ExtractedEntity `json:"entities"`
	Edges    []ExtractedEdge   `json:"edges"`
}

type ExtractedMemory struct {
	Kind       string  `json:"kind"`
	Content    string  `json:"content"`
	Importance float64 `json:"importance"`
	Subject    string  `json:"subject"`
}

type ExtractedEntity struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type ExtractedEdge struct {
	Src string `json:"src"`
	Rel string `json:"rel"`
	Dst string `json:"dst"`
}

const extractPrompt = `你是一个记忆编码器。你的任务是从对话中抽取**值得长期记住**的信息，写入长期记忆库。

判断标准（宁缺毋滥）：
- 关于用户的稳定事实：身份、职业、居住地、家人、健康、偏好、习惯、价值观、重要经历
- 承诺、计划、待办、约定时间
- 用户的情绪模式与雷区（什么让他不安/开心）
- 用户对"你"（贾维斯）的期待与反馈
- 不要记录：一次性的寒暄、通用的知识问答、你自己说过的话（除非用户明确认同了某个约定）

每条记忆写成**独立可读的第三人称陈述句**，包含足够上下文，未来的你能直接看懂。
坏例子：「他说很好」  好例子：「用户在 2024 年 5 月开始学习 Rust，动机是想做一个高性能的代理服务」

记忆类型 kind 只能是：episodic(发生的事) / semantic(事实偏好) / procedural(行事方式) / reflection(洞察) / identity(自我认知) / goal(目标承诺)

importance 是 0~1 的浮点数，表示"未来多重要"：日常偏好 ~0.5，人生大事 ~0.95，一次性的琐事 ~0.2。

同时抽取实体和关系：
- entities: 对话中出现的人、项目、地点、组织、物品、概念。kind 取 person/project/place/org/thing/concept。
- edges: 三元组 src -rel-> dst，rel 用简短动词短语（如"在做"、"属于"、"喜欢"、"住在"、"是朋友"）。src 尽量用"用户"或"贾维斯"作为主体。

只输出 JSON，不要解释：
{
  "memories": [{"kind":"semantic","content":"...","importance":0.7,"subject":"user"}],
  "entities": [{"name":"用户","kind":"person"}],
  "edges": [{"src":"用户","rel":"在做","dst":"贾维斯项目"}]
}

如果这一轮没有值得记的内容，返回 {"memories":[],"entities":[],"edges":[]}。`

// EncodeWithModel 调用小模型做记忆抽取。
func (e *Engine) EncodeWithModel(ctx context.Context, fast llm.Client, transcript string, meta TurnMeta) (*ExtractResult, error) {
	if strings.TrimSpace(transcript) == "" {
		return &ExtractResult{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()

	user := fmt.Sprintf("当前时间：%s\n\n对话片段：\n%s\n\n请抽取记忆。",
		time.Now().Format("2006-01-02 15:04 Monday"), transcript)

	res := &ExtractResult{}
	err := llm.CompleteJSON(ctx, fast, llm.Request{
		System:      extractPrompt,
		Messages:    []llm.Message{llm.TextMessage(llm.RoleUser, user)},
		Temperature: 0.2,
		// 不写死上限：辅助端点的 max_tokens 由用户配置，
		// 0 表示交给客户端用该端点的默认值（fast_max_tokens）。
		MaxTokens: 0,
	}, res)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// TurnMeta 携带写记忆时的上下文。
type TurnMeta struct {
	SessionID string
	Source    string
	Situation string // 关系描述，帮助模型判断重要性
}

// Persist 把抽取结果落库。
func (e *Engine) Persist(ctx context.Context, res *ExtractResult, meta TurnMeta) ([]*Memory, error) {
	if res == nil {
		return nil, nil
	}
	var saved []*Memory

	// 先把模型抽取的实体名单整理好。中文实体（人名、项目名）靠规则几乎抽不出来，
	// 而模型在这一步能给出很准的结果，所以要把它们回填到刚写入的记忆上，
	// 否则「按实体检索」「图扩散」对这些关键实体完全失效。
	var modelEntities []string
	for _, ent := range res.Entities {
		if name := strings.TrimSpace(ent.Name); name != "" {
			modelEntities = append(modelEntities, name)
		}
	}
	// 加上边三元组里出现的主体与客体（即使 entities 字段漏了）
	for _, ed := range res.Edges {
		for _, s := range []string{ed.Src, ed.Dst} {
			if s = strings.TrimSpace(s); s != "" {
				modelEntities = append(modelEntities, s)
			}
		}
	}
	modelEntities = dedupe(modelEntities)

	for _, item := range res.Memories {
		content := strings.TrimSpace(item.Content)
		if content == "" || len([]rune(content)) < 4 {
			continue
		}
		kind := Kind(item.Kind)
		if !kind.Valid() {
			kind = KindEpisodic
		}
		imp := item.Importance
		if imp <= 0 {
			imp = estimateImportance(content, kind)
		}
		subject := item.Subject
		if subject == "" {
			subject = "user"
		}
		// 把这条记忆里确实出现的模型实体挂上去
		var ents []string
		lower := strings.ToLower(content)
		for _, name := range modelEntities {
			if strings.Contains(lower, strings.ToLower(name)) {
				ents = append(ents, name)
			}
		}
		if len(ents) == 0 {
			ents = ExtractEntities(content)
		}
		m, err := e.Remember(ctx, RememberInput{
			Kind: kind, Content: content, Importance: imp, Subject: subject,
			Source: meta.Source, SessionID: meta.SessionID, Entities: ents,
		})
		if err != nil {
			continue
		}
		saved = append(saved, m)
	}
	// 实体表补充（模型给的 kind 更精确）
	now := store.Now()
	for _, ent := range res.Entities {
		name := strings.TrimSpace(ent.Name)
		if name == "" {
			continue
		}
		kind := ent.Kind
		if kind == "" {
			kind = "thing"
		}
		_, _ = e.db.SQL().ExecContext(ctx, `
			INSERT INTO entities(name, kind, mentions, first_seen, last_seen)
			VALUES(?,?,1,?,?)
			ON CONFLICT(name) DO UPDATE SET mentions = mentions + 1, last_seen = excluded.last_seen`,
			name, kind, now, now)
	}
	var srcID string
	if len(saved) > 0 {
		srcID = saved[0].ID
	}
	for _, ed := range res.Edges {
		_ = e.AddEdge(ctx, strings.TrimSpace(ed.Src), strings.TrimSpace(ed.Rel), strings.TrimSpace(ed.Dst), srcID)
	}
	return saved, nil
}

// ---------- 遗忘 ----------

// Retention 计算艾宾浩斯式保留率。
//
//	retention(t) = exp(-Δt_days / S)
//	S = 2.3·e^{3.6·importance} + 2.5·access + 6·emotional      （pinned 近似不变）
//
// 稳定性 S 对 importance 取**指数**而非线性，这是有意的：
// 人类记忆对「重要事件」的衰减不是缓慢变好，而是近乎不衰减
// （闪光灯记忆 flashbulb memory, Brown & Kulik 1977）。
// 线性模型会让普通偏好和人生大事以同一速率遗忘，这与直觉不符。
func (e *Engine) Retention(m *Memory, now time.Time) float64 {
	updated := time.Unix(m.UpdatedAt, 0)
	days := now.Sub(updated).Hours() / 24
	if days < 0 {
		days = 0
	}
	stability := 2.3*math.Exp(3.6*m.Importance) +
		2.5*float64(m.AccessCount) +
		6*m.Emotional
	if m.Pinned {
		stability += 1e5
	}
	if stability <= 0 {
		stability = 1
	}
	return math.Exp(-days / stability)
}

// ArchiveMatch 只按明确的 id 或唯一的原文片段归档。语义检索允许联想和补位，
// 不能把排名第一的候选直接当作用户想要遗忘的记忆。
func (e *Engine) ArchiveMatch(ctx context.Context, id, query string) (*Memory, error) {
	id, query = strings.TrimSpace(id), strings.TrimSpace(query)
	if id == "" && query == "" {
		return nil, fmt.Errorf("需要记忆 id 或非空的原文片段")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if id == "" {
		var matches int
		err := e.db.SQL().QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(MIN(id), '') FROM (
				SELECT id FROM memories WHERE archived = 0 AND instr(lower(content), lower(?)) > 0 LIMIT 2
			)`, query).Scan(&matches, &id)
		if err != nil || matches == 0 {
			return nil, err
		}
		if matches > 1 {
			return nil, fmt.Errorf("匹配到多条记忆，请用 recall 确认要归档的 id")
		}
	}
	m, err := e.Get(ctx, id)
	if err != nil || m == nil || m.Archived {
		return nil, err
	}
	if m.Pinned {
		return nil, fmt.Errorf("置顶记忆不能自动归档")
	}
	ok, err := e.archiveLocked(ctx, m.ID)
	if err != nil || !ok {
		return nil, err
	}
	m.Archived = true
	return m, nil
}

// 自动归档只在数据库确实更新一行后移除索引，置顶和重复请求都不改动索引。
func (e *Engine) archiveLocked(ctx context.Context, id string) (bool, error) {
	result, err := e.db.SQL().ExecContext(ctx,
		`UPDATE memories SET archived = 1 WHERE id = ? AND archived = 0 AND pinned = 0`, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	e.unindexLocked(id)
	return true, nil
}

// Forget 归档低保留率记忆并返回归档数量。
func (e *Engine) Forget(ctx context.Context) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	rows, err := e.db.SQL().QueryContext(ctx,
		`SELECT id, importance, emotional, access_count, pinned, updated_at FROM memories WHERE archived = 0`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var toArchive []string
	now := time.Now()
	for rows.Next() {
		var (
			id     string
			m      Memory
			pinned int
		)
		if err := rows.Scan(&id, &m.Importance, &m.Emotional, &m.AccessCount, &pinned, &m.UpdatedAt); err != nil {
			return 0, err
		}
		m.Pinned = pinned != 0
		if m.Pinned {
			continue
		}
		if e.Retention(&m, now) < e.cfg.ArchiveBelow {
			toArchive = append(toArchive, id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	archived := 0
	for _, id := range toArchive {
		ok, err := e.archiveLocked(ctx, id)
		if err != nil {
			return archived, err
		}
		if ok {
			archived++
		}
	}
	return archived, nil
}

// DecayReport 描述当前记忆的留存分布，供 UI 展示"遗忘曲线"。
type DecayReport struct {
	Points      []DecayPoint `json:"points"`
	WillArchive int          `json:"will_archive"`
}

type DecayPoint struct {
	ID          string  `json:"id"`
	Content     string  `json:"content"`
	Kind        string  `json:"kind"`
	Retention   float64 `json:"retention"`
	Importance  float64 `json:"importance"`
	AccessCount int     `json:"access_count"`
}

func (e *Engine) Decay(ctx context.Context, limit int) (*DecayReport, error) {
	if limit <= 0 {
		limit = 60
	}
	rows, err := e.db.SQL().QueryContext(ctx,
		`SELECT id, kind, content, importance, emotional, access_count, pinned, updated_at
		 FROM memories WHERE archived = 0 ORDER BY updated_at DESC LIMIT ?`, limit*3)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// Points 必须是非 nil 切片：nil 会被序列化成 JSON null，
	// 前端对 null 做 .length / .map 会直接抛错并把整棵 React 树卸载（黑屏）。
	rep := &DecayReport{Points: []DecayPoint{}}
	now := time.Now()
	for rows.Next() {
		var (
			m      Memory
			kind   string
			pinned int
		)
		if err := rows.Scan(&m.ID, &kind, &m.Content, &m.Importance, &m.Emotional,
			&m.AccessCount, &pinned, &m.UpdatedAt); err != nil {
			continue
		}
		m.Kind = Kind(kind)
		m.Pinned = pinned != 0
		r := e.Retention(&m, now)
		if r < e.cfg.ArchiveBelow {
			rep.WillArchive++
		}
		content := m.Content
		if rs := []rune(content); len(rs) > 70 {
			content = string(rs[:70]) + "…"
		}
		rep.Points = append(rep.Points, DecayPoint{
			ID: m.ID, Content: content, Kind: kind,
			Retention: round3(r), Importance: m.Importance, AccessCount: m.AccessCount,
		})
	}
	sort.Slice(rep.Points, func(i, j int) bool { return rep.Points[i].Retention < rep.Points[j].Retention })
	if len(rep.Points) > limit {
		rep.Points = rep.Points[:limit]
	}
	return rep, nil
}

// Consolidate 让模型检视最近的记忆，提炼反思、合并冗余。
// 这是"睡眠中的记忆巩固"——互补学习系统里慢速皮层通路的模拟。
type ConsolidateResult struct {
	Reflections []struct {
		Content    string  `json:"content"`
		Importance float64 `json:"importance"`
	} `json:"reflections"`
	MergeIDs  [][]string `json:"merge_ids"`
	ForgetIDs []string   `json:"forget_ids"`
	Summary   string     `json:"summary"`
}

const consolidatePrompt = `你正在执行记忆巩固（类似人类睡眠时的记忆重放与抽象化）。

你会看到：人格与关系状态、最近的情景记忆。
你的任务是：
1. 提炼 1~3 条**洞察型记忆**（reflection）：从多条具体事件中归纳出的、关于用户或关于这段关系的规律。要具体、可行动，禁止空话。
   坏例子：「用户在努力学习」
   好例子：「用户在被催促时效率反而下降，他需要先自己想清楚，此时应该给空间而不是给方案」
2. 找出**语义重复**的记忆组，给出可合并的 id 组（每组 2~4 个，保留组内第一条）。
3. 找出**已过期 / 已被推翻 / 毫无价值**的记忆 id，建议遗忘。
4. 写一句对当前关系状态的总结。
只使用下方列出的 id，置顶记忆不参与合并或遗忘，每个 id 最多使用一次。

只输出 JSON：
{"reflections":[{"content":"...","importance":0.8}],"merge_ids":[["id1","id2"]],"forget_ids":["id3"],"summary":"..."}`

func (e *Engine) Consolidate(ctx context.Context, fast llm.Client, persona, relation string) (*ConsolidateResult, error) {
	recent, err := e.Recent(ctx, 45)
	if err != nil {
		return nil, err
	}
	if len(recent) < 4 {
		return &ConsolidateResult{}, nil
	}
	var sb strings.Builder
	eligible := make(map[string]*Memory, len(recent))
	for _, m := range recent {
		if !m.Pinned {
			eligible[m.ID] = m
		}
		fmt.Fprintf(&sb, "- [%s] id=%s pinned=%t imp=%.2f %s\n", m.Kind, m.ID, m.Pinned, m.Importance, m.Content)
	}
	user := fmt.Sprintf("人格：%s\n关系状态：%s\n\n最近的记忆：\n%s", persona, relation, sb.String())
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	res := &ConsolidateResult{}
	if err := llm.CompleteJSON(ctx, fast, llm.Request{
		System:      consolidatePrompt,
		Messages:    []llm.Message{llm.TextMessage(llm.RoleUser, user)},
		Temperature: 0.35,
		MaxTokens:   0,
	}, res); err != nil {
		return nil, err
	}

	for _, r := range res.Reflections {
		if strings.TrimSpace(r.Content) == "" {
			continue
		}
		imp := r.Importance
		if imp <= 0 {
			imp = 0.7
		}
		_, _ = e.Remember(ctx, RememberInput{
			Kind: KindReflect, Content: r.Content, Importance: imp,
			Subject: "jarvis", Source: "consolidation",
		})
	}

	// 模型只可操作本轮见过的非置顶记忆。忽略重复、冲突及未提供的 id。
	for _, group := range res.MergeIDs {
		if len(group) < 2 || len(group) > 4 || len(dedupe(group)) != len(group) {
			continue
		}
		var members []*Memory
		for _, id := range group {
			if m := eligible[id]; m != nil {
				members = append(members, m)
			}
		}
		if len(members) != len(group) {
			continue
		}
		if err := e.mergeMemories(ctx, members); err != nil {
			return nil, err
		}
		for _, id := range group {
			delete(eligible, id)
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	for _, id := range res.ForgetIDs {
		before := eligible[id]
		if before == nil {
			continue
		}
		m, err := e.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if m == nil || m.UpdatedAt != before.UpdatedAt || m.Content != before.Content {
			continue
		}
		if _, err := e.archiveLocked(ctx, id); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// 生成向量期间允许用户编辑记忆。任一成员已变更时，放弃整组合并。
func (e *Engine) mergeMemories(ctx context.Context, members []*Memory) error {
	keep := *members[0]
	entities := slices.Clone(keep.Entities)
	for _, m := range members[1:] {
		if !strings.Contains(keep.Content, m.Content) {
			keep.Content += "；" + m.Content
		}
		entities = append(entities, m.Entities...)
	}
	keep.Entities = dedupe(entities)
	if keep.Content != members[0].Content {
		keep.Importance = math.Min(1, keep.Importance+0.05)
	}
	vec := e.embedOne(ctx, keep.Content)

	e.mu.Lock()
	defer e.mu.Unlock()
	tx, err := e.db.SQL().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range members {
		var ok bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM memories WHERE id = ? AND archived = 0 AND pinned = 0
			AND updated_at = ? AND content = ? AND importance = ?
		)`, m.ID, m.UpdatedAt, m.Content, m.Importance).Scan(&ok)
		if err != nil || !ok {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE memories SET content = ?, importance = ?,
		entities = ?, embedding = ?, updated_at = ? WHERE id = ?`,
		keep.Content, keep.Importance, mustJSON(keep.Entities), store.EncodeVector(vec), store.Now(), keep.ID); err != nil {
		return err
	}
	for _, other := range members[1:] {
		if _, err = tx.ExecContext(ctx, `UPDATE memories SET archived = 1 WHERE id = ?`, other.ID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, m := range members {
		e.unindexLocked(m.ID)
	}
	e.indexLocked(&keep, vec)
	return nil
}

func (h *HashEmbedder) embedAll(texts []string) [][]float32 {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = h.encode(t)
	}
	return out
}

// Graph 导出实体关系图，供前端可视化。
type Graph struct {
	Nodes []GraphNode `json:"nodes"`
	Edges []GraphEdge `json:"edges"`
}

type GraphNode struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	Mentions int    `json:"mentions"`
	IsSelf   bool   `json:"is_self"`
}

type GraphEdge struct {
	Source string  `json:"source"`
	Target string  `json:"target"`
	Label  string  `json:"label"`
	Weight float64 `json:"weight"`
}

func (e *Engine) GraphData(ctx context.Context, limit int) (*Graph, error) {
	if limit <= 0 {
		limit = 80
	}
	g := &Graph{}
	rows, err := e.db.SQL().QueryContext(ctx,
		`SELECT name, kind, mentions FROM entities ORDER BY mentions DESC LIMIT ?`, limit)
	if err != nil {
		return g, err
	}
	names := map[string]bool{}
	for rows.Next() {
		var n GraphNode
		if err := rows.Scan(&n.Label, &n.Kind, &n.Mentions); err != nil {
			continue
		}
		n.ID = strings.ToLower(n.Label)
		n.IsSelf = n.Label == "用户" || strings.EqualFold(n.Label, "贾维斯") ||
			strings.EqualFold(n.Label, "jarvis") || strings.EqualFold(n.Label, "user")
		names[n.ID] = true
		g.Nodes = append(g.Nodes, n)
	}
	rows.Close()

	erows, err := e.db.SQL().QueryContext(ctx,
		`SELECT src, rel, dst, weight FROM edges ORDER BY weight DESC LIMIT ?`, limit*3)
	if err != nil {
		return g, nil
	}
	defer erows.Close()
	for erows.Next() {
		var src, rel, dst string
		var w float64
		if err := erows.Scan(&src, &rel, &dst, &w); err != nil {
			continue
		}
		srcID, dstID := strings.ToLower(src), strings.ToLower(dst)
		if !names[srcID] || !names[dstID] {
			continue
		}
		g.Edges = append(g.Edges, GraphEdge{Source: srcID, Target: dstID, Label: rel, Weight: w})
	}
	return g, nil
}

// Export 导出全部记忆（JSON），用于备份。
func (e *Engine) Export(ctx context.Context) ([]map[string]any, error) {
	mems, _, err := e.List(ctx, nil, true, 100000, 0)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(mems))
	for _, m := range mems {
		out = append(out, map[string]any{
			"id": m.ID, "kind": m.Kind, "content": m.Content, "summary": m.Summary,
			"importance": m.Importance, "emotional": m.Emotional,
			"pinned": m.Pinned, "archived": m.Archived, "entities": m.Entities,
			"subject": m.Subject, "created_at": m.CreatedAt,
		})
	}
	return out, nil
}

// Import 恢复备份。
func (e *Engine) Import(ctx context.Context, items []map[string]any) (int, error) {
	n := 0
	for _, it := range items {
		// 同时支持 Export 返回的 []string 和 HTTP 解码得到的 []any。
		var m Memory
		data, err := json.Marshal(it)
		if err != nil {
			return n, err
		}
		if err := json.Unmarshal(data, &m); err != nil || strings.TrimSpace(m.Content) == "" {
			continue
		}
		if !m.Kind.Valid() {
			m.Kind = KindSemantic
		}
		if uuid.Validate(m.ID) != nil {
			m.ID = ""
		}
		restored, err := e.Remember(ctx, RememberInput{
			Kind: m.Kind, Content: m.Content, Summary: m.Summary, Importance: m.Importance,
			Subject: m.Subject, Source: "import", Pinned: m.Pinned, archived: m.Archived,
			Emotional: m.Emotional, Entities: m.Entities, backupID: m.ID, createdAt: m.CreatedAt,
		})
		if err != nil {
			return n, err
		}
		if restored != nil {
			n++
		}
	}
	return n, nil
}
