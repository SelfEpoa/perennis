package llm

import (
	"fmt"
	"time"

	"github.com/jarvis-agent/jarvis/internal/config"
)

// New 根据配置构造对话客户端。
func New(c config.LLMConfig) Client {
	timeout := time.Duration(c.TimeoutSecs) * time.Second
	policy := RetryPolicy{
		MaxRetries: c.MaxRetries,
		Interval:   time.Duration(c.RetryIntervalMS) * time.Millisecond,
	}
	// 每个端点把自己的推理旋钮与输出上限带进客户端：
	// Chat 与 Fast 可能是两条完全不同的端点，这一层绝不能共享任何默认值。
	switch config.Protocol(c.Protocol) {
	case config.ProtocolAnthropic:
		client := NewAnthropic(c.BaseURL, c.APIKey, c.Model, timeout, c.ExtraHeaders)
		client.Reasoning = c.ReasoningEffort
		client.ThinkingMode = c.ThinkingMode
		client.ThinkingBudget = c.ThinkingBudget
		client.Effort = c.AnthropicEffort
		client.MaxTokensDefault = c.MaxTokens
		client.Retry = policy
		return client
	default:
		client := NewOpenAI(c.BaseURL, c.APIKey, c.Model, timeout, c.ExtraHeaders)
		client.Reasoning = c.ReasoningEffort
		client.MaxTokensDefault = c.MaxTokens
		client.Retry = policy
		return client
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
