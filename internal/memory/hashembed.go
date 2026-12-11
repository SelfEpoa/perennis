package memory

import (
	"context"
	"hash/fnv"
	"math"
)

// HashEmbedder 是零依赖的确定性向量化器：
// 把字符 n-gram 特征用 FNV 哈希投影到固定维度，再 L2 归一化。
//
// 它当然比不上真正的语义模型，但有两个关键优点：
//  1. 离线可用，用户不配置 embedding 也能获得模糊匹配能力；
//  2. 对拼写变体、同词根、中文近似短语有稳定的部分召回。
//
// 设计参考 "Hashing Trick" (Weinberger et al., 2009) 与
// SIF 加权思想（Arora et al., 2017）中的降权高频特征。
type HashEmbedder struct {
	dim int
}

func NewHashEmbedder(dim int) *HashEmbedder {
	if dim <= 0 {
		dim = 384
	}
	return &HashEmbedder{dim: dim}
}

func (h *HashEmbedder) Name() string    { return "hash-ngram" }
func (h *HashEmbedder) Dimensions() int { return h.dim }

func (h *HashEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = h.encode(t)
	}
	return out, nil
}

func (h *HashEmbedder) encode(text string) []float32 {
	vec := make([]float32, h.dim)
	tokens := Tokenize(text)
	if len(tokens) == 0 {
		return vec
	}

	add := func(feature string, weight float32) {
		hv := fnv.New64a()
		_, _ = hv.Write([]byte(feature))
		sum := hv.Sum64()
		idx := int(sum % uint64(h.dim))
		sign := float32(1)
		if sum&(1<<63) != 0 {
			sign = -1
		}
		vec[idx] += sign * weight
		// 第二个哈希桶降低碰撞影响
		idx2 := int((sum >> 17) % uint64(h.dim))
		vec[idx2] += sign * weight * 0.5
	}

	// 词级 + 词二元组 + 字符三元组
	for i, tok := range tokens {
		w := float32(TokenWeight(tok))
		if isStopword(tok) {
			w *= 0.35
		}
		add("w:"+tok, w)
		if i+1 < len(tokens) {
			add("b:"+tok+"_"+tokens[i+1], 0.8)
		}
		rs := []rune(tok)
		for j := 0; j+2 < len(rs); j++ {
			add("c:"+string(rs[j:j+3]), 0.4)
		}
	}
	// L2 归一化
	var norm float64
	for _, v := range vec {
		norm += float64(v) * float64(v)
	}
	if norm > 0 {
		inv := float32(1 / math.Sqrt(norm))
		for i := range vec {
			vec[i] *= inv
		}
	}
	return vec
}
