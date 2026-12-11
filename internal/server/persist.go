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
			"protocol":     string(c.Chat.Protocol),
			"base_url":     c.Chat.BaseURL,
			"api_key":      c.Chat.APIKey,
			"model":        c.Chat.Model,
			"temperature":  c.Chat.Temperature,
			"max_tokens":   c.Chat.MaxTokens,
			"timeout_secs": c.Chat.TimeoutSecs,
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
