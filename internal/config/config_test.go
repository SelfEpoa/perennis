package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultIsUsable(t *testing.T) {
	c := Default()
	if c.Chat.Protocol != ProtocolOpenAI {
		t.Errorf("默认协议: %s", c.Chat.Protocol)
	}
	if c.Memory.MaxCoreMemories <= 0 {
		t.Error("核心记忆数应为正")
	}
	if c.Mind.Name == "" || c.Mind.Persona == "" {
		t.Error("应有默认名字与人格")
	}
}

func TestLoadNonexistentFallsBackToDefaults(t *testing.T) {
	c, err := Load("/nonexistent/path/x.yaml")
	if err != nil {
		t.Fatalf("不存在的配置不应报错: %v", err)
	}
	if c.Chat.Model == "" {
		t.Error("应回落到默认模型")
	}
}

func TestLoadYAMLAndNormalize(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	os.WriteFile(p, []byte(`
chat:
  protocol: ANTHROPIC
  base_url: https://api.anthropic.com/
  model: claude-x
  api_key: sk-ant
memory:
  max_core_memories: 9
mind:
  name: 星期五
data_dir: `+filepath.Join(dir, "data")+`
`), 0o644)

	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Chat.Protocol != ProtocolAnthropic {
		t.Errorf("协议应小写归一: %s", c.Chat.Protocol)
	}
	if c.Chat.BaseURL != "https://api.anthropic.com" {
		t.Errorf("末尾斜杠应去掉: %s", c.Chat.BaseURL)
	}
	if c.Memory.MaxCoreMemories != 9 {
		t.Errorf("自定义值丢失: %d", c.Memory.MaxCoreMemories)
	}
	if c.Mind.Name != "星期五" {
		t.Errorf("名字: %s", c.Mind.Name)
	}
	// fast 未配置时应复用 chat
	if c.Fast.Model != "claude-x" || c.Fast.APIKey != "sk-ant" {
		t.Errorf("fast 应复用 chat: %+v", c.Fast)
	}
	if c.Fast.Temperature > 0.5 {
		t.Errorf("fast 应低温: %f", c.Fast.Temperature)
	}
	if !c.Configured() {
		t.Error("已填 key 应视为已配置")
	}
}

func TestEnvOverridesYAML(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	os.WriteFile(p, []byte("chat:\n  model: from-yaml\n  api_key: yaml-key\ndata_dir: "+filepath.Join(dir, "d")+"\n"), 0o644)

	t.Setenv("JARVIS_MODEL", "from-env")
	t.Setenv("JARVIS_API_KEY", "env-key")
	t.Setenv("JARVIS_TEMPERATURE", "1.1")

	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Chat.Model != "from-env" {
		t.Errorf("env 应覆盖 yaml: %s", c.Chat.Model)
	}
	if c.Chat.APIKey != "env-key" {
		t.Errorf("key 应被覆盖: %s", c.Chat.APIKey)
	}
	if c.Chat.Temperature != 1.1 {
		t.Errorf("温度: %f", c.Chat.Temperature)
	}
}

func TestOpenAIEnvConvention(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "sk-openai")
	t.Setenv("OPENAI_MODEL", "gpt-x")
	c, err := Load(filepath.Join(dir, "none.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Chat.APIKey != "sk-openai" {
		t.Errorf("应读取 OPENAI_API_KEY: %q", c.Chat.APIKey)
	}
	if c.Chat.Model != "gpt-x" {
		t.Errorf("应读取 OPENAI_MODEL: %q", c.Chat.Model)
	}
	if c.Chat.Protocol != ProtocolOpenAI {
		t.Errorf("协议: %s", c.Chat.Protocol)
	}
}

func TestAnthropicEnvConvention(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant")
	t.Setenv("ANTHROPIC_MODEL", "claude-x")
	c, err := Load(filepath.Join(dir, "none.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Chat.Protocol != ProtocolAnthropic {
		t.Errorf("应切到 anthropic 协议: %s", c.Chat.Protocol)
	}
	if c.Chat.Model != "claude-x" {
		t.Errorf("模型: %s", c.Chat.Model)
	}
	if c.Chat.BaseURL != "https://api.anthropic.com" {
		t.Errorf("默认 base_url: %s", c.Chat.BaseURL)
	}
}

func TestDataDirIsCreated(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nested", "data")
	t.Setenv("JARVIS_DATA_DIR", target)
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.DataDir); err != nil {
		t.Fatalf("数据目录应被创建: %v", err)
	}
}

func TestEmptyPersonaFallsBack(t *testing.T) {
	c := Default()
	if len([]rune(c.Mind.Persona)) < 20 {
		t.Error("默认人格描述太短，无法支撑稳定人设")
	}
}

// TestFollowFastIsStrictlyChat 跟随就是严格跟随。
//
// 回归：syncFast / FollowChat 曾经"贴心"地保留 Fast 上残留的推理旋钮，
// 于是设置界面显示「使用主模型」，实际发出去的 reasoning_effort 却是
// 上一次独立配置留下的 low。用户在界面上完全看不到这个值，也就无从发现。
func TestFollowFastIsStrictlyChat(t *testing.T) {
	c := Default()
	c.Chat.Protocol = ProtocolAnthropic
	c.Chat.BaseURL = "https://api.anthropic.com"
	c.Chat.Model = "claude-x"
	c.Chat.APIKey = "chat-key"
	c.Chat.MaxTokens = 16384 // 预算必须 < max_tokens，否则归一化会把它置 0
	c.Chat.ReasoningEffort = "high"
	c.Chat.ThinkingMode = "adaptive"
	c.Chat.ThinkingBudget = 8192
	c.Chat.AnthropicEffort = "xhigh"
	c.Chat.Modalities = []string{"text", "image"}

	// Fast 上残留一套完全不同的旧配置
	c.Fast = c.Chat
	c.Fast.FollowChat = true
	c.Fast.Model = "old-fast"
	c.Fast.ReasoningEffort = "low"
	c.Fast.ThinkingMode = "enabled"
	c.Fast.ThinkingBudget = 1024
	c.Fast.AnthropicEffort = "low"
	c.Fast.Modalities = []string{"text"}
	c.Fast.MaxTokens = 900

	// 走一遍归一化（这就是 putConfig 之后 happen 的路径）
	if err := Normalize(c); err != nil {
		t.Fatal(err)
	}
	c.FollowChat(c.Chat)

	if c.Fast.Model != "claude-x" {
		t.Errorf("跟随型应使用主模型，实际 %q", c.Fast.Model)
	}
	if c.Fast.ReasoningEffort != "high" {
		t.Errorf("跟随型推理级别应等于主模型 high，实际 %q", c.Fast.ReasoningEffort)
	}
	if c.Fast.ThinkingMode != "adaptive" {
		t.Errorf("跟随型思考模式应等于主模型 adaptive，实际 %q", c.Fast.ThinkingMode)
	}
	if c.Fast.AnthropicEffort != "xhigh" {
		t.Errorf("跟随型思考深度应等于主模型 xhigh，实际 %q", c.Fast.AnthropicEffort)
	}
	if c.Fast.ThinkingBudget != 8192 {
		t.Errorf("跟随型思考预算应等于主模型 8192，实际 %d", c.Fast.ThinkingBudget)
	}
	if len(c.Fast.Modalities) != 2 {
		t.Errorf("跟随型模态应等于主模型 [text image]，实际 %v", c.Fast.Modalities)
	}
	// 但输出上限与温度保持辅助端点自己的轻量值
	if c.Fast.MaxTokens != 900 {
		t.Errorf("跟随型的输出上限应保持轻量 900，实际 %d", c.Fast.MaxTokens)
	}
}

// TestIndependentFastKeepsItsOwnKnobs 独立型绝不被 Chat 覆盖。
func TestIndependentFastKeepsItsOwnKnobs(t *testing.T) {
	c := Default()
	c.Chat.Protocol = ProtocolAnthropic
	c.Chat.Model = "claude-x"
	c.Chat.ReasoningEffort = "high"
	c.Chat.ThinkingMode = "adaptive"
	c.Chat.AnthropicEffort = "xhigh"
	c.Chat.Modalities = []string{"text", "image", "audio"}

	c.Fast = c.Chat
	c.Fast.FollowChat = false
	c.Fast.Protocol = ProtocolOpenAI
	c.Fast.BaseURL = "https://api.deepseek.com/v1"
	c.Fast.APIKey = "fast-key"
	c.Fast.Model = "deepseek-chat"
	c.Fast.ReasoningEffort = "low"
	c.Fast.ThinkingMode = ""
	c.Fast.AnthropicEffort = ""
	c.Fast.Modalities = []string{"text"}
	c.Fast.MaxTokens = 700

	if err := Normalize(c); err != nil {
		t.Fatal(err)
	}
	c.FollowChat(c.Chat)

	if c.Fast.Protocol != ProtocolOpenAI || c.Fast.Model != "deepseek-chat" {
		t.Errorf("独立型端点被覆盖了: %s %s", c.Fast.Protocol, c.Fast.Model)
	}
	if c.Fast.ReasoningEffort != "low" {
		t.Errorf("独立型推理级别被覆盖: %q", c.Fast.ReasoningEffort)
	}
	if len(c.Fast.Modalities) != 1 || c.Fast.Modalities[0] != "text" {
		t.Errorf("独立型模态被覆盖: %v", c.Fast.Modalities)
	}
	if c.Fast.MaxTokens != 700 {
		t.Errorf("独立型输出上限被覆盖: %d", c.Fast.MaxTokens)
	}
}
