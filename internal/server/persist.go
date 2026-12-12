package server

import (
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/jarvis-agent/jarvis/internal/config"
)

// runtimePath 是保存"用户在界面上改动过"的配置的位置。
// 与启动时的 config.yaml 分离，保证 env 变量仍然是最高优先级。
func runtimePath() string {
	if p := os.Getenv("JARVIS_CONFIG"); p != "" {
		return p
	}
	return "config.local.yaml"
}

// SaveRuntime 把可编辑的配置落盘。
func SaveRuntime(c *config.Config) error {
	path := runtimePath()
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	payload := map[string]any{
		"server": map[string]any{
			"addr":       c.Server.Addr,
			"static_dir": c.Server.StaticDir,
		},
		"chat": map[string]any{
			"protocol":          string(c.Chat.Protocol),
			"base_url":          c.Chat.BaseURL,
			"api_key":           c.Chat.APIKey,
			"model":             c.Chat.Model,
			"temperature":       c.Chat.Temperature,
			"max_tokens":        c.Chat.MaxTokens,
			"timeout_secs":      c.Chat.TimeoutSecs,
			"reasoning_effort":  c.Chat.ReasoningEffort,
			"thinking_mode":     c.Chat.ThinkingMode,
			"thinking_budget":   c.Chat.ThinkingBudget,
			"anthropic_effort":  c.Chat.AnthropicEffort,
			"max_retries":       c.Chat.MaxRetries,
			"retry_interval_ms": c.Chat.RetryIntervalMS,
			"max_rounds":        c.Chat.MaxRounds,
			"modalities":        c.Chat.Modalities,
		},
		"tools": map[string]any{
			"enable_bash":       c.Tools.EnableBash,
			"shell":             c.Tools.Shell,
			"work_dir":          c.Tools.WorkDir,
			"bash_timeout_secs": c.Tools.BashTimeoutSecs,
		},
		// fast 段必须一起落盘。
		//
		// 这里以前只写了 chat：用户把辅助模型配成「独立供应商 + 自己的 Key」后，
		// 只要重启就静默变回跟随主模型——界面上一看还是独立，实际跑的是主模型。
		// 跟随型也要写：把 follow_chat: true 显式落下去，下次启动才不会
		// 因为「有 fast 段」被当成独立配置。
		"fast": map[string]any{
			"follow_chat":      c.Fast.FollowChat,
			"protocol":         string(c.Fast.Protocol),
			"base_url":         c.Fast.BaseURL,
			"api_key":          c.Fast.APIKey,
			"model":            c.Fast.Model,
			"temperature":      c.Fast.Temperature,
			"max_tokens":       c.Fast.MaxTokens,
			"timeout_secs":     c.Fast.TimeoutSecs,
			"reasoning_effort": c.Fast.ReasoningEffort,
			"thinking_mode":    c.Fast.ThinkingMode,
			"thinking_budget":  c.Fast.ThinkingBudget,
			"anthropic_effort": c.Fast.AnthropicEffort,
			"modalities":       c.Fast.Modalities,
		},
		"mind": map[string]any{
			"name":    c.Mind.Name,
			"persona": c.Mind.Persona,
		},
		"proactive": map[string]any{
			"enabled":          c.Proactive.Enabled,
			"min_idle_minutes": c.Proactive.MinIdleMinutes,
			"cooldown_minutes": c.Proactive.CooldownMinutes,
			"daily_quota":      c.Proactive.DailyQuota,
		},
		"memory": map[string]any{
			"max_core_memories": c.Memory.MaxCoreMemories,
			"half_life_hours":   c.Memory.HalfLifeHours,
			"consolidate_every": c.Memory.ConsolidateEvery,
			"graph_spread":      c.Memory.GraphSpread,
		},
		"data_dir": c.DataDir,
	}
	raw, err := yaml.Marshal(payload)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}
