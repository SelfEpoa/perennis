package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Embedder 把文本转向量。
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Dimensions() int
	Name() string
}

// HTTPEmbedder 支持 OpenAI /embeddings 与 Anthropic 生态常见的兼容端点。
type HTTPEmbedder struct {
	BaseURL     string
	APIKey      string
	Model       string
	Protocol    string
	Dimensions_ int
	client      *http.Client
}

func NewHTTPEmbedder(baseURL, apiKey, model, protocol string, dims int) *HTTPEmbedder {
	if protocol == "" {
		protocol = "openai"
	}
	return &HTTPEmbedder{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		APIKey:      apiKey,
		Model:       model,
		Protocol:    protocol,
		Dimensions_: dims,
		client:      &http.Client{Timeout: 60 * time.Second},
	}
}

func (e *HTTPEmbedder) Name() string { return "http:" + e.Model }

func (e *HTTPEmbedder) Dimensions() int {
	if e.Dimensions_ > 0 {
		return e.Dimensions_
	}
	return 1536
}

func (e *HTTPEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	// 分批，避免单请求过大。
	const batch = 32
	out := make([][]float32, 0, len(texts))
	for i := 0; i < len(texts); i += batch {
		end := i + batch
		if end > len(texts) {
			end = len(texts)
		}
		vecs, err := e.embedBatch(ctx, texts[i:end])
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

func (e *HTTPEmbedder) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	body := map[string]any{"model": e.Model, "input": texts}
	if e.Dimensions_ > 0 && e.Protocol == "openai" {
		body["dimensions"] = e.Dimensions_
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	url := e.BaseURL
	if !strings.HasSuffix(url, "/embeddings") {
		url += "/embeddings"
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		if e.Protocol == "anthropic" {
			hreq.Header.Set("x-api-key", e.APIKey)
			hreq.Header.Set("anthropic-version", "2023-06-01")
		}
		hreq.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	resp, err := e.client.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("embedding 请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, &APIError{Status: resp.StatusCode, Body: string(raw)}
	}
	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析 embedding 响应失败: %w", err)
	}
	if len(parsed.Data) != len(texts) {
		return nil, fmt.Errorf("embedding 返回数量不匹配: want %d got %d", len(texts), len(parsed.Data))
	}
	out := make([][]float32, len(texts))
	for _, d := range parsed.Data {
		if d.Index >= 0 && d.Index < len(out) {
			out[d.Index] = d.Embedding
		}
	}
	return out, nil
}
