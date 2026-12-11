package memory

import (
	"math"
	"sort"
	"sync"
)

// BM25 (Robertson & Zaragoza, 2009) 的内存实现。
// 语料量级：单个用户的长期记忆，通常 10^3~10^5，全量内存索引完全可行。
type BM25 struct {
	mu     sync.RWMutex
	docs   map[string][]string // id -> tokens
	df     map[string]int      // term -> 文档频率
	length map[string]int
	total  int
	k1     float64
	b      float64
}

func NewBM25() *BM25 {
	return &BM25{
		docs:   map[string][]string{},
		df:     map[string]int{},
		length: map[string]int{},
		k1:     1.2,
		b:      0.75,
	}
}

func (x *BM25) Upsert(id, text string) {
	tokens := Tokenize(text)
	x.mu.Lock()
	defer x.mu.Unlock()
	if old, ok := x.docs[id]; ok {
		x.total -= len(old)
		seen := map[string]bool{}
		for _, t := range old {
			if !seen[t] {
				seen[t] = true
				x.df[t]--
				if x.df[t] <= 0 {
					delete(x.df, t)
				}
			}
		}
	}
	x.docs[id] = tokens
	x.length[id] = len(tokens)
	x.total += len(tokens)
	seen := map[string]bool{}
	for _, t := range tokens {
		if !seen[t] {
			seen[t] = true
			x.df[t]++
		}
	}
}

func (x *BM25) Remove(id string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	old, ok := x.docs[id]
	if !ok {
		return
	}
	x.total -= len(old)
	seen := map[string]bool{}
	for _, t := range old {
		if !seen[t] {
			seen[t] = true
			x.df[t]--
			if x.df[t] <= 0 {
				delete(x.df, t)
			}
		}
	}
	delete(x.docs, id)
	delete(x.length, id)
}

func (x *BM25) Len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.docs)
}

// Search 返回按 BM25 分数降序的 (id, score)。
func (x *BM25) Search(query string, limit int) []Scored {
	qTokens := Tokenize(query)
	if len(qTokens) == 0 {
		return nil
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	n := len(x.docs)
	if n == 0 {
		return nil
	}
	avgdl := float64(x.total) / float64(n)
	if avgdl <= 0 {
		avgdl = 1
	}

	// 去重 query 词，但保留重复次数作为权重（短查询里重复=强调）。
	qCount := map[string]int{}
	for _, t := range qTokens {
		qCount[t]++
	}

	scores := make([]Scored, 0, 32)
	// 预计算 idf（带背景字频先验的平滑版本），避免 docs × terms 重复取对数。
	idfCache := make(map[string]float64, len(qCount))
	for term := range qCount {
		idfCache[term] = smoothedIDF(n, x.df[term], term)
	}
	for id, tokens := range x.docs {
		var score float64
		tf := map[string]int{}
		for _, t := range tokens {
			if _, ok := qCount[t]; ok {
				tf[t]++
			}
		}
		if len(tf) == 0 {
			continue
		}
		dl := float64(x.length[id])
		for term, f := range tf {
			idf := idfCache[term]
			denom := float64(f) + x.k1*(1-x.b+x.b*dl/avgdl)
			score += float64(qCount[term]) * idf * (float64(f) * (x.k1 + 1)) / denom
		}
		if score > 0 {
			scores = append(scores, Scored{ID: id, Score: score})
		}
	}
	sort.Slice(scores, func(i, j int) bool { return scores[i].Score > scores[j].Score })
	if limit > 0 && len(scores) > limit {
		scores = scores[:limit]
	}
	return scores
}

// Scored 是检索结果的最小单元。
type Scored struct {
	ID    string  `json:"id"`
	Score float64 `json:"score"`
}

// RRF 融合多路排序结果 (Cormack et al., SIGIR 2009)。
// score(d) = Σ_i w_i / (k + rank_i(d))
func RRF(lists [][]Scored, k float64, weights []float64) []Scored {
	if k <= 0 {
		k = 60
	}
	acc := map[string]float64{}
	for i, list := range lists {
		w := 1.0
		if i < len(weights) {
			w = weights[i]
		}
		for rank, item := range list {
			acc[item.ID] += w / (k + float64(rank+1))
		}
	}
	out := make([]Scored, 0, len(acc))
	for id, s := range acc {
		out = append(out, Scored{ID: id, Score: s})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

// normalize 把任意分数列压缩到 [0,1]，用于后续加权求和。
func normalize(in []Scored) []Scored {
	if len(in) == 0 {
		return in
	}
	max := in[0].Score
	if max <= 0 {
		max = 1
	}
	out := make([]Scored, len(in))
	for i, s := range in {
		out[i] = Scored{ID: s.ID, Score: s.Score / max}
	}
	return out
}

// scoreFusion 融合多路检索结果，保留通道内的分数差距。
//
// 每个通道内部用 max 归一化（保留相对差距），再乘通道权重求和。
// 与 RRF 的区别：RRF 是 rank-based，对分数差距完全免疫；
// 这里在语料量小、通道分数可比的情况下保留更多信息。
//
// 对 BM25 额外用 sqrt 压缩——BM25 分数的分布长尾很重，
// 不压缩会让个别强命中垄断排序。
func scoreFusion(queryText string, lists [][]Scored, weights []float64) []Scored {
	acc := map[string]float64{}
	for i, list := range lists {
		if len(list) == 0 {
			continue
		}
		w := 1.0
		if i < len(weights) {
			w = weights[i]
		}
		if w == 0 {
			continue
		}
		// 找通道内最大值
		maxScore := 0.0
		for _, s := range list {
			if s.Score > maxScore {
				maxScore = s.Score
			}
		}
		if maxScore <= 0 {
			continue
		}
		for _, s := range list {
			v := s.Score / maxScore
			if i == 0 {
				// BM25 通道：压长尾
				v = math.Sqrt(v)
			}
			acc[s.ID] += w * v
		}
	}
	if len(acc) == 0 {
		return nil
	}
	out := make([]Scored, 0, len(acc))
	for id, s := range acc {
		out = append(out, Scored{ID: id, Score: s})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}
