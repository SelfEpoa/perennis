package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/config"
)

// ModelInfo 是供应商返回的一个模型条目。
type ModelInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	// Created 是秒级时间戳，仅用于排序（新的在前）。
	Created int64 `json:"created,omitempty"`
}

// ModelList 是一次「问供应商要模型列表」的结果。
type ModelList struct {
	Protocol string `json:"protocol"`
	BaseURL  string `json:"base_url"`
	// Endpoint 是真正命中的地址，方便用户看懂为什么成功/失败。
	Endpoint string      `json:"endpoint"`
	Models   []ModelInfo `json:"models"`
	// Error 非空表示没拿到列表（Key 不对、端点不提供该接口等）。
	Error string `json:"error,omitempty"`
}

// ListModels 向供应商拉取它支持的模型清单。
//
// 为什么不把它做成「配置项」而是每次现拉：模型上下架很频繁，
// 缓存下来第二天就可能选到一个已经下线的模型；一次列表请求很便宜。
//
// 端点不唯一：很多网关把 OpenAI 协议挂在根路径上，不透传 /v1，
// 也有把 /v1 写进 base_url 的。所以按候选顺序试，命中即止。
func ListModels(ctx context.Context, c config.LLMConfig) ModelList {
	out := ModelList{Protocol: string(c.Protocol), BaseURL: c.BaseURL}
	if strings.TrimSpace(c.BaseURL) == "" {
		out.Error = "还没有填服务地址"
		return out
	}
	if strings.TrimSpace(c.APIKey) == "" {
		out.Error = "还没有填 API Key"
		return out
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	for _, ep := range modelEndpoints(c) {
		models, err := fetchModels(ctx, c, ep)
		if err != nil {
			lastErr = err
			continue
		}
		sort.SliceStable(models, func(i, j int) bool {
			if models[i].Created != models[j].Created {
				return models[i].Created > models[j].Created
			}
			return models[i].ID < models[j].ID
		})
		out.Models = models
		out.Endpoint = ep
		return out
	}
	if lastErr != nil {
		out.Error = lastErr.Error()
	} else {
		out.Error = "没能从供应商拿到模型列表"
	}
	return out
}

// modelEndpoints 返回该配置下值得尝试的「模型列表」地址，按可信度排序。
func modelEndpoints(c config.LLMConfig) []string {
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return nil
	}
	// 已经指向具体接口的，回退到它的根。
	if i := strings.Index(base, "/chat/completions"); i > 0 {
		base = base[:i]
	}
	if i := strings.Index(base, "/messages"); i > 0 {
		base = base[:i]
	}
	switch config.Protocol(c.Protocol) {
	case config.ProtocolAnthropic:
		// Anthropic 官方是 /v1/models；网关有时直接透传根路径。
		cands := []string{}
		if strings.HasSuffix(base, "/v1") {
			cands = append(cands, base+"/models")
		} else {
			cands = append(cands, base+"/v1/models", base+"/models")
		}
		return dedupe(cands)
	default:
		cands := []string{base + "/models"}
		if !strings.HasSuffix(base, "/v1") {
			// OpenAI 兼容网关常见两种：base 已含 /v1，或 base 是根。
			cands = append(cands, base+"/v1/models")
		}
		return dedupe(cands)
	}
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func fetchModels(ctx context.Context, c config.LLMConfig, endpoint string) ([]ModelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if config.Protocol(c.Protocol) == config.ProtocolAnthropic {
		req.Header.Set("anthropic-version", "2023-06-01")
		req.Header.Set("x-api-key", c.APIKey)
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	} else {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	for k, v := range c.ExtraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 失败: %w", endpoint, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, &APIError{Status: resp.StatusCode, Body: truncate(string(raw), 300)}
	}
	models, err := parseModelList(raw)
	if err != nil {
		return nil, fmt.Errorf("%s 返回的不是模型列表: %w", endpoint, err)
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("%s 返回了空列表", endpoint)
	}
	return models, nil
}

// parseModelList 同时吃两家协议的形状：
//
//	OpenAI     {"data":[{"id":"gpt-4o","created":123}]}
//	Anthropic  {"data":[{"id":"claude-...","display_name":"Claude","created_at":"..."}]}
//	有些网关只返回 {"models":["a","b"]}
func parseModelList(raw []byte) ([]ModelInfo, error) {
	var envelope struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			DisplayName string `json:"display_name"`
			Created     int64  `json:"created"`
			CreatedAt   string `json:"created_at"`
		} `json:"data"`
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	out := make([]ModelInfo, 0, len(envelope.Data))
	for _, d := range envelope.Data {
		id := strings.TrimSpace(d.ID)
		if id == "" {
			id = strings.TrimSpace(d.Name)
		}
		if id == "" {
			continue
		}
		name := strings.TrimSpace(d.DisplayName)
		if name == "" {
			name = id
		}
		out = append(out, ModelInfo{ID: id, DisplayName: name, Created: d.Created})
	}
	for _, m := range envelope.Models {
		var s string
		if json.Unmarshal(m, &s) == nil && strings.TrimSpace(s) != "" {
			out = append(out, ModelInfo{ID: strings.TrimSpace(s), DisplayName: strings.TrimSpace(s)})
			continue
		}
		var obj ModelInfo
		if json.Unmarshal(m, &obj) == nil && obj.ID != "" {
			if obj.DisplayName == "" {
				obj.DisplayName = obj.ID
			}
			out = append(out, obj)
		}
	}
	return out, nil
}

// FilterModels 做模糊匹配：子串（忽略大小写）优先，其次是「顺序包含」的宽松匹配，
// 这样输入 "son4" 也能命中 "claude-sonnet-4-20250514"。
func FilterModels(models []ModelInfo, query string) []ModelInfo {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return models
	}
	type scored struct {
		m ModelInfo
		s int
	}
	var hits []scored
	for _, m := range models {
		id := strings.ToLower(m.ID)
		name := strings.ToLower(m.DisplayName)
		switch {
		case strings.HasPrefix(id, q):
			hits = append(hits, scored{m, 0})
		case strings.Contains(id, q), strings.Contains(name, q):
			hits = append(hits, scored{m, 1})
		case subsequence(q, id):
			hits = append(hits, scored{m, 2})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].s != hits[j].s {
			return hits[i].s < hits[j].s
		}
		return hits[i].m.ID < hits[j].m.ID
	})
	out := make([]ModelInfo, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.m)
	}
	return out
}

// subsequence 判断 q 的字符是否按顺序出现在 s 里（不要求连续）。
func subsequence(q, s string) bool {
	if q == "" {
		return true
	}
	rs := []rune(s)
	i := 0
	for _, r := range rs {
		if i < len(q) && rune(q[i]) == r {
			i++
			if i == len(q) {
				return true
			}
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
