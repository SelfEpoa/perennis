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
