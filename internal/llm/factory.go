package llm

import (
	"fmt"
	"time"

	"github.com/jarvis-agent/jarvis/internal/config"
)

// New 根据配置构造对话客户端。
func New(c config.LLMConfig) Client {
	timeout := time.Duration(c.TimeoutSecs) * time.Second
	switch config.Protocol(c.Protocol) {
	case config.ProtocolAnthropic:
		return NewAnthropic(c.BaseURL, c.APIKey, c.Model, timeout, c.ExtraHeaders)
	default:
		return NewOpenAI(c.BaseURL, c.APIKey, c.Model, timeout, c.ExtraHeaders)
	}
}

// NewEmbeddingClient 根据配置构造向量化客户端；未启用时返回 nil。
func NewEmbeddingClient(c config.EmbeddingConfig) Embedder {
	if !c.Enabled {
		return nil
	}
	return NewHTTPEmbedder(c.BaseURL, c.APIKey, c.Model, string(c.Protocol), c.Dimensions)
}

// Describe 输出人类可读的端点描述，用于界面展示与排错。
func Describe(c config.LLMConfig) string {
	return fmt.Sprintf("%s · %s", c.Protocol, c.Model)
}
