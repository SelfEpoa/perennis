package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// Kind 是记忆类型，对应 Tulving 的记忆分类 + Agent 特有的反思/身份/目标。
type Kind string

const (
	KindEpisodic   Kind = "episodic"   // 发生过的事
	KindSemantic   Kind = "semantic"   // 事实与偏好
	KindProcedural Kind = "procedural" // 做事方式
	KindReflect    Kind = "reflection" // 反思洞察
	KindIdentity   Kind = "identity"   // 自我叙事
	KindGoal       Kind = "goal"       // 目标/承诺/提醒
)

func (k Kind) Valid() bool {
	switch k {
	case KindEpisodic, KindSemantic, KindProcedural, KindReflect, KindIdentity, KindGoal:
		return true
	}
	return false
}

// Memory 是一条长期记忆。
type Memory struct {
	ID          string   `json:"id"`
	Kind        Kind     `json:"kind"`
	Content     string   `json:"content"`
	Summary     string   `json:"summary"`
	Importance  float64  `json:"importance"`
	Emotional   float64  `json:"emotional"`
	AccessCount int      `json:"access_count"`
	Pinned      bool     `json:"pinned"`
	Archived    bool     `json:"archived"`
	Source      string   `json:"source"`
	SessionID   string   `json:"session_id"`
	Subject     string   `json:"subject"`
	Entities    []string `json:"entities"`
	CreatedAt   int64    `json:"created_at"`
	UpdatedAt   int64    `json:"updated_at"`
	LastAccess  int64    `json:"last_access"`
	Score       float64  `json:"score,omitempty"`
	// Components 记录检索各分量，便于前端展示"为什么想起这件事"。
	Components map[string]float64 `json:"components,omitempty"`

	vec []float32
}

type Config struct {
	MaxCore       int
	HalfLifeHours float64
	ArchiveBelow  float64
	// DisableGraphSpread 默认开启图扩散，置 true 才关闭。
	// 用反向语义是为了让零值 Config 得到「推荐默认」。
	DisableGraphSpread bool
	VectorWeight       float64
	BM25Weight         float64
}

// Engine 是记忆系统的门面。
type Engine struct {
	db       *store.DB
	bm25     *BM25
	embedder llm.Embedder
	cfg      Config

	mu              sync.RWMutex
	vec             map[string][]float32 // 内存向量索引（同时持久化到 sqlite）
	ent             map[string][]string  // entity -> memory ids
	indexedEntities map[string][]string  // memory id -> 已加入索引的实体名
	// usingHashEmbedder 标记当前是否在退化模式（无真实向量接口）。
	usingHashEmbedder bool
}

func NewEngine(db *store.DB, embedder llm.Embedder, cfg Config) (*Engine, error) {
	if cfg.MaxCore <= 0 {
		cfg.MaxCore = 14
	}
	if cfg.HalfLifeHours <= 0 {
		cfg.HalfLifeHours = 168
	}
	if cfg.ArchiveBelow <= 0 {
		cfg.ArchiveBelow = 0.12
	}
	if cfg.VectorWeight == 0 && cfg.BM25Weight == 0 {
		// 默认分词法优先。中文短查询上 BM25 的精度普遍优于弱向量。
		cfg.VectorWeight = 0.45
		cfg.BM25Weight = 0.55
	}
	usingHash := false
	if embedder == nil {
		embedder = NewHashEmbedder(384)
		usingHash = true
		// 哈希向量只有「模糊分词」的强度，没有真正的语义泛化能力。
		// 因此降低它的融合权重，避免它把词法通道排对的结果搞乱。
		// 配了真 embedding 接口时这里不会生效。
		cfg.VectorWeight *= 0.5
	}
	e := &Engine{
		db:                db,
		bm25:              NewBM25(),
		embedder:          embedder,
		cfg:               cfg,
		usingHashEmbedder: usingHash,
		vec:               map[string][]float32{},
		ent:               map[string][]string{},
		indexedEntities:   map[string][]string{},
	}
	if err := e.reload(); err != nil {
		return nil, err
	}
	return e, nil
}

// reload 从磁盘重建内存索引。
func (e *Engine) reload() error {
	rows, err := e.db.SQL().Query(
		`SELECT id, content, summary, entities, embedding FROM memories WHERE archived = 0`)
	if err != nil {
		return err
	}
	defer rows.Close()
	e.mu.Lock()
	defer e.mu.Unlock()
	for rows.Next() {
		var (
			id, content, summary, entities string
			emb                            []byte
		)
		if err := rows.Scan(&id, &content, &summary, &entities, &emb); err != nil {
			return err
		}
		var names []string
		_ = json.Unmarshal([]byte(entities), &names)
		e.indexLocked(&Memory{ID: id, Content: content, Summary: summary, Entities: names}, store.DecodeVector(emb))
	}
	return rows.Err()
}

// 三个索引只包含活跃记忆。调用方持有 e.mu，并已完成数据库写入。
func (e *Engine) unindexLocked(id string) {
	e.bm25.Remove(id)
	delete(e.vec, id)
	for _, name := range e.indexedEntities[id] {
		ids := slices.DeleteFunc(e.ent[name], func(v string) bool { return v == id })
		if len(ids) == 0 {
			delete(e.ent, name)
		} else {
			e.ent[name] = ids
		}
	}
	delete(e.indexedEntities, id)
}

func (e *Engine) indexLocked(m *Memory, vec []float32) {
	e.bm25.Upsert(m.ID, m.Content+" "+m.Summary)
	if len(vec) > 0 {
		e.vec[m.ID] = vec
	}
	for _, name := range dedupe(m.Entities) {
		key := strings.ToLower(name)
		e.ent[key] = append(e.ent[key], m.ID)
		e.indexedEntities[m.ID] = append(e.indexedEntities[m.ID], key)
	}
}

// Remember 写入一条记忆并建立图链接。
type RememberInput struct {
	Kind       Kind
	Content    string
	Summary    string
	Importance float64
	Emotional  float64
	Subject    string
	Source     string
	SessionID  string
	Entities   []string
	Pinned     bool
	// 手动添加时保留用户指定的分类等属性，即使内容与现有记录相同。
	KeepSeparate bool
	// JSON 备份可含归档记录。导入时保留标识，重试时跳过已恢复的记录。
	archived  bool
	backupID  string
	createdAt int64
}

func (e *Engine) Remember(ctx context.Context, in RememberInput) (*Memory, error) {
	content := strings.TrimSpace(in.Content)
	if content == "" {
		return nil, fmt.Errorf("记忆内容为空")
	}
	if !in.Kind.Valid() {
		in.Kind = KindEpisodic
	}
	if in.Importance <= 0 {
		in.Importance = estimateImportance(content, in.Kind)
	}
	if in.Importance > 1 {
		in.Importance = 1
	}
	if in.Subject == "" {
		in.Subject = "user"
	}

	entities := in.Entities
	if len(entities) == 0 {
		entities = ExtractEntities(content)
	}
	entities = dedupe(entities)

	// 恢复备份按原始 id 去重，避免把用途不同但内容相似的两条记忆合并。
	id := in.backupID
	if id != "" {
		existing, err := e.Get(ctx, id)
		if err != nil || existing != nil {
			return nil, err
		}
	}
	// 在锁外生成一次向量，查重和写入共用。查重到落库期间不能并发归档同一条记忆。
	var vec []float32
	if !in.archived {
		vec = e.embedOne(ctx, content)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if id == "" && !in.KeepSeparate {
		if match := e.nearDuplicateLocked(vec); match != "" {
			m, err := e.Get(ctx, match)
			if err != nil {
				return nil, err
			}
			if m != nil && !m.Archived {
				return e.reinforce(ctx, m, content)
			}
		}
	}
	if id == "" {
		id = uuid.NewString()
	}

	now := store.Now()
	m := &Memory{
		ID: id, Kind: in.Kind, Content: content, Summary: in.Summary,
		Importance: in.Importance, Emotional: in.Emotional,
		Pinned: in.Pinned, Archived: in.archived, Source: in.Source, SessionID: in.SessionID,
		Subject: in.Subject, Entities: entities,
		CreatedAt: now, UpdatedAt: now, LastAccess: now,
	}
	if in.createdAt > 0 {
		m.CreatedAt = in.createdAt
	}

	m.vec = vec
	entJSON, _ := json.Marshal(entities)

	result, err := e.db.SQL().ExecContext(ctx, `
		INSERT INTO memories(id, kind, content, summary, importance, emotional, access_count,
			pinned, archived, source, session_id, subject, entities, embedding,
			created_at, updated_at, last_access)
		VALUES(?,?,?,?,?,?,0,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`,
		m.ID, string(m.Kind), m.Content, m.Summary, m.Importance, m.Emotional,
		boolInt(m.Pinned), boolInt(m.Archived), m.Source, m.SessionID, m.Subject, string(entJSON),
		store.EncodeVector(vec), m.CreatedAt, m.UpdatedAt, m.LastAccess)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		// 生成向量期间，另一条导入请求可能已恢复同一 id。
		return nil, err
	}

	if m.Archived {
		return m, nil
	}
	e.indexLocked(m, vec)
	e.upsertEntities(ctx, entities)
	go e.linkRelated(context.Background(), m)
	return m, nil
}

func (e *Engine) reinforce(ctx context.Context, m *Memory, addition string) (*Memory, error) {
	now := store.Now()
	newContent := m.Content
	if addition != "" && !strings.Contains(m.Content, addition) && len(addition) < len(m.Content)*2 {
		newContent = m.Content + "；" + addition
	}
	_, err := e.db.SQL().ExecContext(ctx,
		`UPDATE memories SET access_count = access_count + 1, last_access = ?, updated_at = ?,
		 content = ?, importance = MIN(1.0, importance + 0.05) WHERE id = ?`,
		now, now, newContent, m.ID)
	if err != nil {
		return nil, err
	}
	m.AccessCount++
	m.LastAccess = now
	m.UpdatedAt = now
	m.Content = newContent
	e.bm25.Upsert(m.ID, newContent+" "+m.Summary)
	return m, nil
}

func (e *Engine) nearDuplicateLocked(vec []float32) string {
	if len(vec) == 0 {
		return ""
	}
	var bestID string
	best := 0.94
	for id, v := range e.vec {
		s := store.Cosine(vec, v)
		if s > best {
			best, bestID = s, id
		}
	}
	return bestID
}

func (e *Engine) embedOne(ctx context.Context, text string) []float32 {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	vs, err := e.embedder.Embed(ctx, []string{text})
	if err != nil || len(vs) == 0 {
		// 失败时退化到本地哈希向量，保证写入不中断。
		local, _ := NewHashEmbedder(384).Embed(ctx, []string{text})
		if len(local) > 0 {
			return local[0]
		}
		return nil
	}
	return vs[0]
}

func (e *Engine) embedMany(ctx context.Context, texts []string) [][]float32 {
	if len(texts) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	vs, err := e.embedder.Embed(ctx, texts)
	if err != nil || len(vs) != len(texts) {
		return NewHashEmbedder(384).embedAll(texts)
	}
	return vs
}

// upsertEntities 维护实体表。
func (e *Engine) upsertEntities(ctx context.Context, names []string) {
	now := store.Now()
	for _, n := range names {
		_, _ = e.db.SQL().ExecContext(ctx, `
			INSERT INTO entities(name, kind, mentions, first_seen, last_seen)
			VALUES(?, 'thing', 1, ?, ?)
			ON CONFLICT(name) DO UPDATE SET mentions = mentions + 1, last_seen = excluded.last_seen`,
			n, now, now)
	}
}

// AddEdge 写入三元组（幂等累加权重）。
//
// 写入前先把两个端点补进 entities。不补的话关系图会丢边：GraphData 只渲染
// 两个端点都在实体表里的边（否则画不出节点），模型在抽取三元组时写下的
// 端点若从未作为独立实体被提及过，那条边就永远只存在于表里、界面上看不到。
// 真实库里就撞到过：edges 99 条，关系图只显示 96 条。
func (e *Engine) AddEdge(ctx context.Context, src, rel, dst, sourceID string) error {
	if src == "" || rel == "" || dst == "" {
		return nil
	}
	e.ensureEntities(ctx, src, dst)
	_, err := e.db.SQL().ExecContext(ctx, `
		INSERT INTO edges(id, src, rel, dst, weight, source_id, created_at)
		VALUES(?,?,?,?,1,?,?)
		ON CONFLICT(src, rel, dst) DO UPDATE SET weight = weight + 1`,
		uuid.NewString(), src, rel, dst, sourceID, store.Now())
	return err
}

// ensureEntities 保证给定名字在 entities 表里存在。
//
// 用 mentions=0 插入：这两个名字这次并没有被「提及」进正文，
// 只是作为一条关系的端点出现。给 1 会让节点半径虚胖，也会让
// 「提及次数」这个统计口径失真。已存在时只更新 last_seen。
func (e *Engine) ensureEntities(ctx context.Context, names ...string) {
	now := store.Now()
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		_, _ = e.db.SQL().ExecContext(ctx, `
			INSERT INTO entities(name, kind, mentions, first_seen, last_seen)
			VALUES(?, 'thing', 0, ?, ?)
			ON CONFLICT(name) DO UPDATE SET last_seen = excluded.last_seen`,
			n, now, now)
	}
}

// linkRelated 在后台为新记忆找最近邻并建链（Zettelkasten 式）。
//
// 阈值必须与「用哪种向量」绑定，不能写死一个数。
//
// 回归：这里原本是硬编码 0.78（按真实 embedding 模型校准的），但没配
// embedding 时走的是内置哈希向量（Hashing Trick），它的相似度分布整体
// 低一个量级——真实库里 79 条记忆的 3081 个两两相似度中位数只有 0.069，
// 超过 0.78 的**只有 3 对**。于是「知识实体 75 个、记忆链接 3 条」，
// 关系图看着很丰富，记忆之间却几乎不连。
//
// 现在与检索的置信闸门用同一套分模式阈值（哈希 0.22 / 真实 0.30），
// 再乘一点余量（建链比「召回」更严格：召回错了只是多一条候选，
// 建链错了会往图里塞一条永久的假边）。
func (e *Engine) linkRelated(ctx context.Context, m *Memory) {
	if len(m.vec) == 0 {
		return
	}
	// 建链门槛：哈希模式 0.35，真实模型 0.55。
	// 都比「召回闸门」高，原因是建链是**永久写入**，宁可少连几条。
	//
	// 0.35 是实测定的：真实库里超 0.35 的 13 对全是真相关
	// （k8s 五条互相连、搬家三条、小狗两条），而 0.22 会捞到 115 对，
	// 里面混着大量只是共享「用户」这个词的噪声。
	floor := 0.55
	if e.usingHashEmbedder {
		floor = 0.35
	}
	e.mu.RLock()
	type pair struct {
		id  string
		sim float64
	}
	var cands []pair
	for id, v := range e.vec {
		if id == m.ID {
			continue
		}
		if s := store.Cosine(m.vec, v); s > floor {
			cands = append(cands, pair{id, s})
		}
	}
	e.mu.RUnlock()
	if len(cands) == 0 {
		return
	}
	// 只保留最强的 4 条边，避免图退化成全连接。
	// 从 3 放宽到 4 是因为哈希向量模式下阈值 0.35 只能捞到十几对，
	// 一个话题簇（k8s 5 条、搬家 3 条）里靠后的那条常常排不进前 3。
	for i := 0; i < len(cands) && i < 4; i++ {
		best := i
		for j := i + 1; j < len(cands); j++ {
			if cands[j].sim > cands[best].sim {
				best = j
			}
		}
		cands[i], cands[best] = cands[best], cands[i]
		_, _ = e.db.SQL().ExecContext(ctx,
			`INSERT INTO memory_links(a, b, weight, created_at) VALUES(?,?,?,?)
			 ON CONFLICT(a,b) DO UPDATE SET weight = weight + 1`,
			m.ID, cands[i].id, cands[i].sim, store.Now())
	}
}

// rebuildLinksKey 是「已按新阈值重建过历史链接」的幂等标记。
const rebuildLinksKey = "rebuild_memory_links_v2"

// RebuildLinks 按当前阈值给**已有**记忆补建链接（一次性历史修复）。
//
// 为什么需要它：linkRelated 只在新记忆写入时被调用，阈值改小之后
// 老记忆不会自动重连。真实库里 82 条记忆只有 3 条链接，就是这个原因。
//
// 幂等：靠 kv 标记只跑一次；失败只返回错误，不阻止启动。
// 只补不删：已有链接保留（它们本身没错，只是当时阈值更严）。
func (e *Engine) RebuildLinks(ctx context.Context) (int, error) {
	if v, ok, err := e.db.GetKV(ctx, rebuildLinksKey); err != nil {
		return 0, err
	} else if ok && v == "done" {
		return 0, nil
	}

	floor := 0.55
	if e.usingHashEmbedder {
		floor = 0.35
	}
	e.mu.RLock()
	ids := make([]string, 0, len(e.vec))
	for id := range e.vec {
		ids = append(ids, id)
	}
	vecs := make(map[string][]float32, len(ids))
	for _, id := range ids {
		vecs[id] = e.vec[id]
	}
	e.mu.RUnlock()

	added := 0
	for i, a := range ids {
		va := vecs[a]
		bestIdx := make([]int, 0, 4)
		bestSim := make([]float64, 0, 4)
		for j := i + 1; j < len(ids); j++ {
			b := ids[j]
			if s := store.Cosine(va, vecs[b]); s > floor {
				// 维护一个最多 3 条的「最强邻居」小顶堆（线性版就够，3 条）
				if len(bestIdx) < 4 {
					bestIdx = append(bestIdx, j)
					bestSim = append(bestSim, s)
				} else {
					minI := 0
					for k := 1; k < len(bestSim); k++ {
						if bestSim[k] < bestSim[minI] {
							minI = k
						}
					}
					if s > bestSim[minI] {
						bestIdx[minI] = j
						bestSim[minI] = s
					}
				}
			}
		}
		for k, j := range bestIdx {
			res, err := e.db.SQL().ExecContext(ctx,
				`INSERT INTO memory_links(a, b, weight, created_at) VALUES(?,?,?,?)
				 ON CONFLICT(a,b) DO NOTHING`,
				a, ids[j], bestSim[k], store.Now())
			if err != nil {
				return added, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				added++
			}
		}
	}
	if err := e.db.SetKV(ctx, rebuildLinksKey, "done"); err != nil {
		return added, err
	}
	return added, nil
}

// repairEdgeKey 是「已把孤立边的端点补进实体表」的幂等标记。
const repairEdgeKey = "repair_edge_entities_v1"

// RepairEdgeEntities 把只存在于 edges 表、却不在 entities 表里的端点补上。
//
// 历史原因：AddEdge 早期不维护端点，模型展开的三元组里如果有从未单独
// 作为实体被提及的名字（如「情绪低落事件」），这条边就会在 GraphData
// 里因为「端点找不到节点」被静默跳过——库里有 99 条边，界面只显示 96 条。
//
// 幂等：kv 标记只跑一次；返回本次补了多少行。
func (e *Engine) RepairEdgeEntities(ctx context.Context) (int, error) {
	if v, ok, err := e.db.GetKV(ctx, repairEdgeKey); err != nil {
		return 0, err
	} else if ok && v == "done" {
		return 0, nil
	}

	rows, err := e.db.SQL().QueryContext(ctx, `
		SELECT DISTINCT e.src FROM edges e
		LEFT JOIN entities n ON n.name = e.src WHERE n.name IS NULL
		UNION
		SELECT DISTINCT e.dst FROM edges e
		LEFT JOIN entities n ON n.name = e.dst WHERE n.name IS NULL`)
	if err != nil {
		return 0, err
	}
	var missing []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err == nil && strings.TrimSpace(n) != "" {
			missing = append(missing, n)
		}
	}
	rows.Close()
	if len(missing) > 0 {
		e.ensureEntities(ctx, missing...)
	}
	if err := e.db.SetKV(ctx, repairEdgeKey, "done"); err != nil {
		return len(missing), err
	}
	return len(missing), nil
}

func (e *Engine) Get(ctx context.Context, id string) (*Memory, error) {
	row := e.db.SQL().QueryRowContext(ctx, `SELECT
		id, kind, content, summary, importance, emotional, access_count, pinned, archived,
		source, session_id, subject, entities, created_at, updated_at, last_access
		FROM memories WHERE id = ?`, id)
	m := &Memory{}
	var kind, entities string
	var pinned, archived int
	err := row.Scan(&m.ID, &kind, &m.Content, &m.Summary, &m.Importance, &m.Emotional,
		&m.AccessCount, &pinned, &archived, &m.Source, &m.SessionID, &m.Subject, &entities,
		&m.CreatedAt, &m.UpdatedAt, &m.LastAccess)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m.Kind = Kind(kind)
	m.Pinned = pinned != 0
	m.Archived = archived != 0
	if entities != "" {
		_ = json.Unmarshal([]byte(entities), &m.Entities)
	}
	return m, nil
}

// Query 是检索请求。
type Query struct {
	Text  string
	K     int
	Kinds []Kind
	// Touch 控制是否累加 access_count（内部评估用 false，真正注入上下文用 true）。
	Touch bool
	// RequireMatch 用于显式检索。无匹配时不以最近的记忆补位。
	RequireMatch bool
	// EnsureKinds 命中的类型会获得额外权重。
	BoostKinds []Kind
}

// Retrieve 执行混合检索：词法 + 向量 + 实体 → 校准分数融合 → 图扩散 → 多信号加权。
func (e *Engine) Retrieve(ctx context.Context, q Query) ([]*Memory, error) {
	if q.K <= 0 {
		q.K = e.cfg.MaxCore
	}
	text := strings.TrimSpace(q.Text)
	if text == "" {
		if q.RequireMatch {
			return nil, nil
		}
		return e.recentOfKinds(ctx, q.K, q.Kinds)
	}

	// 1) 词法召回（BM25，带背景字频先验）
	e.mu.RLock()
	lexical := e.bm25.Search(text, 80)
	e.mu.RUnlock()

	// 2) 向量召回
	var semantic []Scored
	qvec := e.embedOne(ctx, text)
	if len(qvec) > 0 {
		e.mu.RLock()
		for id, v := range e.vec {
			s := store.Cosine(qvec, v)
			if s > 0.05 {
				semantic = append(semantic, Scored{ID: id, Score: s})
			}
		}
		e.mu.RUnlock()
		sortScored(semantic)
		if len(semantic) > 0 {
			// 置信度闸门：弱向量（尤其是哈希退化模式）在只有稀疏字面重叠时
			// 会产生 0.05~0.15 的噪声。低于门槛时整条通道本轮舍弃。
			floor := 0.30
			if e.usingHashEmbedder {
				floor = 0.22
			}
			if semantic[0].Score < floor {
				semantic = nil
			}
		}
		if len(semantic) > 80 {
			semantic = semantic[:80]
		}
	}

	// 3) 实体链接召回
	entityHits := e.entityCandidates(text)

	// 4) 分数融合
	//
	// 这里刻意**不用**单纯的 RRF：RRF 只看名次、丢弃绝对分数，
	// 在本项目里是致命的——同一个查询下 BM25 的分数差距（3.25 vs 2.60）
	// 恰恰是判断「哪条真的更相关」的唯一可靠证据，RRF 会把它抹平。
	//
	// 改为：每个通道先归一化到 [0,1]，再按通道权重求和。
	// 跨通道分数不可比的问题，通过「通道内归一化 + 保留通道内
	// 分数比例」解决：BM25 用 softmax 式归一化保留差距，
	// 向量已天然在 [0,1]。这是混合检索在中小语料上的常见做法，
	// 比 RRF 保留更多信息。
	fused := scoreFusion(text, [][]Scored{lexical, semantic, entityHits},
		[]float64{e.cfg.BM25Weight, e.cfg.VectorWeight, 0.55})
	if len(fused) == 0 {
		if q.RequireMatch {
			return nil, nil
		}
		return e.recentOfKinds(ctx, q.K, q.Kinds)
	}
	cand := fused[:min(len(fused), 80)]

	// 5) 图扩散：命中的实体带出邻居
	if !e.cfg.DisableGraphSpread {
		cand = e.spread(ctx, text, cand)
	}

	// 6) 多信号加权
	ids := make([]string, 0, len(cand))
	for _, c := range cand {
		ids = append(ids, c.ID)
	}
	mems, err := e.loadMany(ctx, ids, q.Kinds)
	if err != nil {
		return nil, err
	}
	if len(mems) == 0 && !q.RequireMatch {
		return e.recentOfKinds(ctx, q.K, q.Kinds)
	}
	relScore := map[string]float64{}
	for _, c := range cand {
		relScore[c.ID] = c.Score
	}

	// 信息量加权的内容词覆盖度：第二个精度信号。
	// 融合分里仍然无法区分「命中了实词」与「只命中了虚字」，
	// 这一项用自信息给命中的词加权。
	qContent := ContentTokens(text)
	docText := make(map[string]string, len(mems))
	for _, m := range mems {
		docText[m.ID] = m.Content + " " + m.Summary
	}
	for id, base := range relScore {
		if doc, ok := docText[id]; ok {
			relScore[id] = base * (0.55 + 0.45*ContentOverlap(qContent, doc))
		}
	}
	boost := map[Kind]bool{}
	for _, k := range q.BoostKinds {
		boost[k] = true
	}

	now := store.Now()
	out := make([]*Memory, 0, len(mems))
	for _, m := range mems {
		recency := math.Exp(-math.Ln2 * (float64(now-m.UpdatedAt) / 3600) / e.cfg.HalfLifeHours)
		strength := 1 - math.Exp(-float64(m.AccessCount)/3)
		rel := relScore[m.ID]
		imp := m.Importance
		if m.Pinned {
			imp = math.Min(1, imp+0.35)
		}
		kv := 0.0
		if boost[m.Kind] {
			kv = 0.04
		}
		score := 0.36*rel + 0.24*imp + 0.20*recency + 0.16*strength + 0.04*m.Emotional + kv
		m.Score = score
		m.Components = map[string]float64{
			"relevance":  round3(rel),
			"importance": round3(imp),
			"recency":    round3(recency),
			"strength":   round3(strength),
			"kind":       round3(kv),
		}
		out = append(out, m)
	}
	sortMemories(out)
	if len(out) > q.K {
		out = out[:q.K]
	}
	if q.Touch {
		e.touch(ctx, out)
	}
	return out, nil
}

// spread 做「扩散激活」（spreading activation）。
//
// 这是 HippoRAG (Gutiérrez et al., 2024) 的核心思想：记忆不是孤立字符串，
// 而是通过实体形成一张联想网络。查询命中一个实体时，与之共现实体的记忆
// 也应该被激活——这正是人类「顺着线索想起来」的机制。
//
// 三路激活源：
//  1. 查询里直接出现的实体 → 其关联记忆（强度 1.0）
//  2. 直接命中记忆的共现实体 → 邻居记忆（强度 0.7，一跳）
//  3. edges 三元组的二跳（强度 0.5）
//
// spread 做「扩散激活」（spreading activation）。
//
// 这是 HippoRAG (Gutiérrez et al., 2024) 的核心思想：记忆不是孤立字符串，
// 而是通过实体形成一张联想网络。查询命中一个实体时，与之共现实体的记忆
// 也应该被激活——这正是人类「顺着线索想起来」的机制。
//
// 这里实现的是**记忆-实体二部图上的两跳游走**：
//
//	查询 ──命中──> 实体 A ──> 记忆 M1 ──共现──> 实体 B ──> 记忆 M2
//
// 即：问「妹妹最近怎么样」，先命中记忆「妹妹叫小雨」，从这条记忆
// 共现出实体「小雨」，再由「小雨」激活记忆「小雨在准备考研」。
// 只有这一层两跳，才能带出真正间接但相关的记忆——单跳做不到。
func (e *Engine) spread(ctx context.Context, text string, cand []Scored) []Scored {
	qLower := strings.ToLower(text)
	qTokens := map[string]bool{}
	for _, t := range Tokenize(text) {
		if len([]rune(t)) >= 2 {
			qTokens[strings.ToLower(t)] = true
		}
	}
	for _, t := range ContentTokens(text) {
		if len([]rune(t)) >= 2 {
			qTokens[strings.ToLower(t)] = true
		}
	}
	if len(qTokens) == 0 {
		return cand
	}

	e.mu.RLock()
	// ---- 第一跳：查询 → 实体 → 记忆 ----
	activated := map[string]float64{}   // memoryID -> 激活强度
	hotEntities := map[string]float64{} // entity -> 激活强度
	for name, ids := range e.ent {
		score := 0.0
		switch {
		case qLower == name:
			score = 1.0
		case qTokens[name]:
			score = 0.9
		case len([]rune(name)) >= 2 && strings.Contains(qLower, name):
			score = 0.75
		}
		if score == 0 {
			continue
		}
		hotEntities[name] = math.Max(hotEntities[name], score)
		for _, id := range ids {
			activated[id] = math.Max(activated[id], score)
		}
	}
	// 已在候选里的记忆也有实体，把它们当种子
	seed := map[string]bool{}
	for _, c := range cand {
		seed[c.ID] = true
	}
	// 需要 memory → entities 的反向索引
	for id := range activated {
		seed[id] = true
	}

	// ---- 第二跳：种子记忆 → 共现实体 → 邻居记忆 ----
	neighbors := map[string]float64{}
	if len(seed) > 0 {
		for name, ids := range e.ent {
			// 该实体是否出现在任一种子记忆里
			touchesSeed := 0.0
			for _, id := range ids {
				if seed[id] {
					// 种子记忆贡献的实体激活度
					w := 0.55
					if v, ok := activated[id]; ok {
						w = 0.9 * v
					}
					if w > touchesSeed {
						touchesSeed = w
					}
				}
			}
			if touchesSeed == 0 {
				continue
			}
			hotEntities[name] = math.Max(hotEntities[name], touchesSeed*0.8)
			for _, id := range ids {
				if seed[id] {
					continue
				}
				if v := touchesSeed * 0.7; v > neighbors[id] {
					neighbors[id] = v
				}
			}
		}
	}
	e.mu.RUnlock()

	// ---- 三元组通道：src -rel-> dst 的一跳与两跳 ----
	names := make([]string, 0, len(hotEntities))
	for name := range hotEntities {
		names = append(names, name)
	}
	if len(names) > 0 {
		ph := placeholders(len(names))
		rows, err := e.db.SQL().QueryContext(ctx, `
			SELECT source_id FROM edges WHERE src IN (`+ph+`)
			UNION
			SELECT e2.source_id FROM edges e1 JOIN edges e2 ON e1.dst = e2.src
			WHERE e1.src IN (`+ph+`)
			LIMIT 100`, append(toAny(names), toAny(names)...)...)
		if err == nil {
			for rows.Next() {
				var sid string
				if rows.Scan(&sid) == nil && sid != "" && !seed[sid] {
					if v := 0.45; v > neighbors[sid] {
						neighbors[sid] = v
					}
				}
			}
			rows.Close()
		}
	}

	if len(neighbors) == 0 {
		return cand
	}

	base := 0.0
	if len(cand) > 0 {
		base = cand[len(cand)-1].Score
		if base <= 0 {
			base = cand[0].Score * 0.25
		}
	} else {
		base = 0.35
	}

	var extra []Scored
	for id, w := range neighbors {
		if seed[id] {
			continue
		}
		extra = append(extra, Scored{ID: id, Score: base * 0.85 * math.Min(1, w)})
	}
	sortScored(extra)
	if len(extra) > 30 {
		extra = extra[:30]
	}
	return append(cand, extra...)
}

// Recent 返回最近的活跃记忆，用于没有明确查询时构建上下文。
func (e *Engine) Recent(ctx context.Context, k int) ([]*Memory, error) {
	return e.recentOfKinds(ctx, k, nil)
}

func (e *Engine) recentOfKinds(ctx context.Context, k int, kinds []Kind) ([]*Memory, error) {
	query := `SELECT
		id, kind, content, summary, importance, emotional, access_count, pinned, archived,
		source, session_id, subject, entities, created_at, updated_at, last_access
		FROM memories WHERE archived = 0`
	var args []any
	if len(kinds) > 0 {
		query += ` AND kind IN (` + placeholders(len(kinds)) + `)`
		for _, kind := range kinds {
			args = append(args, string(kind))
		}
	}
	query += ` ORDER BY pinned DESC, importance DESC, updated_at DESC, rowid DESC LIMIT ?`
	rows, err := e.db.SQL().QueryContext(ctx, query, append(args, k)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMemories(rows)
}

func (e *Engine) loadMany(ctx context.Context, ids []string, kinds []Kind) ([]*Memory, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	query := `SELECT
		id, kind, content, summary, importance, emotional, access_count, pinned, archived,
		source, session_id, subject, entities, created_at, updated_at, last_access
		FROM memories WHERE archived = 0 AND id IN (` + placeholders(len(ids)) + `)`
	args := toAny(ids)
	if len(kinds) > 0 {
		query += ` AND kind IN (` + placeholders(len(kinds)) + `)`
		for _, k := range kinds {
			args = append(args, string(k))
		}
	}
	rows, err := e.db.SQL().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMemories(rows)
}

func (e *Engine) touch(ctx context.Context, mems []*Memory) {
	now := store.Now()
	for _, m := range mems {
		_, _ = e.db.SQL().ExecContext(ctx,
			`UPDATE memories SET access_count = access_count + 1, last_access = ? WHERE id = ?`,
			now, m.ID)
	}
}

// List 供 UI 浏览。
func (e *Engine) List(ctx context.Context, kinds []Kind, includeArchived bool, limit, offset int) ([]*Memory, int, error) {
	if limit <= 0 {
		limit = 50
	}
	where := `WHERE 1=1`
	var args []any
	if !includeArchived {
		where += ` AND archived = 0`
	}
	if len(kinds) > 0 {
		where += ` AND kind IN (` + placeholders(len(kinds)) + `)`
		for _, k := range kinds {
			args = append(args, string(k))
		}
	}
	var total int
	if err := e.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM memories `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	q := `SELECT
		id, kind, content, summary, importance, emotional, access_count, pinned, archived,
		source, session_id, subject, entities, created_at, updated_at, last_access
		FROM memories ` + where + ` ORDER BY updated_at DESC, rowid DESC LIMIT ? OFFSET ?`
	listArgs := append(append([]any{}, args...), limit, offset)
	rows, err := e.db.SQL().QueryContext(ctx, q, listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	mems, err := scanMemories(rows)
	return mems, total, err
}

var ErrEmptyContent = errors.New("记忆内容不能为空")

// MemoryPatch 只修改调用者提交的字段。
type MemoryPatch struct {
	Content    *string  `json:"content"`
	Importance *float64 `json:"importance"`
	Pinned     *bool    `json:"pinned"`
	Archived   *bool    `json:"archived"`
	Kind       *Kind    `json:"kind"`
}

func (e *Engine) Update(ctx context.Context, id string, patch MemoryPatch) (*Memory, error) {
	if patch.Content != nil {
		content := strings.TrimSpace(*patch.Content)
		if content == "" {
			return nil, ErrEmptyContent
		}
		patch.Content = &content
	}
	var computedFor string
	var computed []byte
	for {
		m, needEmbedding, err := e.applyPatch(ctx, id, patch, computedFor, computed)
		if !needEmbedding {
			return m, err
		}
		// 网络调用期间可以归档或置顶。返回后用最新记录重新应用提交的字段。
		computedFor = m.Content
		computed = store.EncodeVector(e.embedOne(ctx, computedFor))
	}
}

// applyPatch 返回待生成向量的内容，或在持锁期间一起更新数据库和索引。
func (e *Engine) applyPatch(ctx context.Context, id string, patch MemoryPatch, computedFor string, computed []byte) (*Memory, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, err := e.Get(ctx, id)
	if err != nil || m == nil {
		return nil, false, err
	}
	wasArchived := m.Archived
	if patch.Pinned != nil {
		m.Pinned = *patch.Pinned
	}
	if patch.Archived != nil {
		m.Archived = *patch.Archived
	}
	if patch.Kind != nil && patch.Kind.Valid() {
		m.Kind = *patch.Kind
	}
	if patch.Importance != nil {
		m.Importance = *patch.Importance
	}
	var embedding []byte
	changed := patch.Content != nil && *patch.Content != m.Content
	if changed {
		m.Content = *patch.Content
		m.Summary = ""
		m.Entities = dedupe(ExtractEntities(m.Content))
	} else if err := e.db.SQL().QueryRowContext(ctx,
		`SELECT embedding FROM memories WHERE id = ?`, id).Scan(&embedding); err != nil {
		return nil, false, err
	}
	if !m.Archived && len(embedding) == 0 {
		if computed == nil || computedFor != m.Content {
			return m, true, nil
		}
		embedding = computed
	}
	m.UpdatedAt = store.Now()
	_, err = e.db.SQL().ExecContext(ctx, `
		UPDATE memories SET content = ?, summary = ?, importance = ?, pinned = ?,
		archived = ?, kind = ?, entities = ?, embedding = ?, updated_at = ? WHERE id = ?`,
		m.Content, m.Summary, m.Importance, boolInt(m.Pinned), boolInt(m.Archived),
		string(m.Kind), mustJSON(m.Entities), embedding, m.UpdatedAt, m.ID)
	if err != nil {
		return nil, false, err
	}
	e.unindexLocked(m.ID)
	if !m.Archived {
		e.indexLocked(m, store.DecodeVector(embedding))
		if changed || wasArchived {
			e.ensureEntities(ctx, m.Entities...)
		}
	}
	return m, false, nil
}

func (e *Engine) Delete(ctx context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, err := e.db.SQL().ExecContext(ctx, `DELETE FROM memories WHERE id = ?`, id)
	if err == nil {
		e.unindexLocked(id)
		_, _ = e.db.SQL().ExecContext(ctx, `DELETE FROM memory_links WHERE a = ? OR b = ?`, id, id)
	}
	return err
}

// Stats 汇总记忆规模，供仪表盘展示。
type Stats struct {
	Total         int            `json:"total"`
	Archived      int            `json:"archived"`
	ByKind        map[string]int `json:"by_kind"`
	AvgImportance float64        `json:"avg_importance"`
	Entities      int            `json:"entities"`
	Edges         int            `json:"edges"`
	Links         int            `json:"links"`
}

func (e *Engine) Stats(ctx context.Context) (*Stats, error) {
	s := &Stats{ByKind: map[string]int{}}
	rows, err := e.db.SQL().QueryContext(ctx,
		`SELECT kind, COUNT(*), SUM(archived), AVG(importance) FROM memories GROUP BY kind`)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	var impSum float64
	var impN int
	for rows.Next() {
		var kind string
		var n, arch int
		var avg sql.NullFloat64
		if err := rows.Scan(&kind, &n, &arch, &avg); err != nil {
			continue
		}
		s.Total += n
		s.Archived += arch
		s.ByKind[kind] = n
		if avg.Valid {
			impSum += avg.Float64 * float64(n)
			impN += n
		}
	}
	if impN > 0 {
		s.AvgImportance = round3(impSum / float64(impN))
	}
	_ = e.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM entities`).Scan(&s.Entities)
	_ = e.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM edges`).Scan(&s.Edges)
	_ = e.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_links`).Scan(&s.Links)
	return s, nil
}

// ---------- 辅助 ----------

type rowScanner interface {
	Next() bool
	Scan(dest ...any) error
}

func scanMemories(rows rowScanner) ([]*Memory, error) {
	var out []*Memory
	for rows.Next() {
		m := &Memory{}
		var kind, entities string
		var pinned, archived int
		if err := rows.Scan(&m.ID, &kind, &m.Content, &m.Summary, &m.Importance, &m.Emotional,
			&m.AccessCount, &pinned, &archived, &m.Source, &m.SessionID, &m.Subject, &entities,
			&m.CreatedAt, &m.UpdatedAt, &m.LastAccess); err != nil {
			return nil, err
		}
		m.Kind = Kind(kind)
		m.Pinned = pinned != 0
		m.Archived = archived != 0
		if entities != "" {
			_ = json.Unmarshal([]byte(entities), &m.Entities)
		}
		out = append(out, m)
	}
	return out, rows.(interface{ Err() error }).Err()
}

func sortScored(s []Scored) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j].Score > s[j-1].Score; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func sortMemories(s []*Memory) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j].Score > s[j-1].Score; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func toAny[T any](in []T) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

func argsTwice(names []string) []any {
	out := make([]any, 0, len(names)*2)
	for _, n := range names {
		out = append(out, n)
	}
	for _, n := range names {
		out = append(out, n)
	}
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func round3(f float64) float64 { return math.Round(f*1000) / 1000 }

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

// StatsCount 返回内存索引中的活跃记忆数（供启动日志使用）。
func (e *Engine) StatsCount() int { return e.bm25.Len() }

// entityCandidates 把查询文本映射到实体，再召回挂在这些实体上的记忆。
// 这是知识图谱式的「精确匹配 + 邻域」通道，与词法/向量通道互补：
// 词法通道怕同义改述，向量通道怕专名（哈希向量对专名很弱），
// 实体通道恰好在这两处最强。
func (e *Engine) entityCandidates(text string) []Scored {
	q := strings.ToLower(text)
	if strings.TrimSpace(q) == "" {
		return nil
	}
	tokens := map[string]bool{}
	for _, t := range Tokenize(text) {
		tokens[strings.ToLower(t)] = true
	}
	acc := map[string]float64{}
	e.mu.RLock()
	for name, ids := range e.ent {
		score := 0.0
		switch {
		case q == name:
			score = 1.0
		case strings.Contains(q, name):
			// 实体名越长，命中越具体
			score = 0.55 + 0.01*float64(len([]rune(name)))
		case tokens[name]:
			score = 0.8
		}
		if score == 0 {
			continue
		}
		if score > 1 {
			score = 1
		}
		for _, id := range ids {
			if score > acc[id] {
				acc[id] = score
			}
		}
	}
	e.mu.RUnlock()
	if len(acc) == 0 {
		return nil
	}
	out := make([]Scored, 0, len(acc))
	for id, s := range acc {
		out = append(out, Scored{ID: id, Score: s})
	}
	sortScored(out)
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}
