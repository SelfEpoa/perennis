package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Protocol 决定使用 OpenAI 兼容协议还是 Anthropic 协议。
type Protocol string

const (
	ProtocolOpenAI    Protocol = "openai"
	ProtocolAnthropic Protocol = "anthropic"
)

// LLMConfig 是一个模型端点的完整描述。
type LLMConfig struct {
	Protocol     Protocol          `yaml:"protocol"`
	BaseURL      string            `yaml:"base_url"`
	APIKey       string            `yaml:"api_key"`
	Model        string            `yaml:"model"`
	Temperature  float64           `yaml:"temperature"`
	MaxTokens    int               `yaml:"max_tokens"`
	TimeoutSecs  int               `yaml:"timeout_secs"`
	ExtraHeaders map[string]string `yaml:"extra_headers"`
}

// EmbeddingConfig 描述向量化端点，可选。
type EmbeddingConfig struct {
	Enabled    bool     `yaml:"enabled"`
	Protocol   Protocol `yaml:"protocol"`
	BaseURL    string   `yaml:"base_url"`
	APIKey     string   `yaml:"api_key"`
	Model      string   `yaml:"model"`
	Dimensions int      `yaml:"dimensions"`
}

type ServerConfig struct {
	Addr string `yaml:"addr"`
	// StaticDir 为空时使用内嵌前端。
	StaticDir string `yaml:"static_dir"`
}

type MemoryConfig struct {
	// MaxCoreMemories 进入核心上下文的记忆条数上限。
	MaxCoreMemories int `yaml:"max_core_memories"`
	// HalfLifeHours 遗忘曲线的"热度"半衰期。
	HalfLifeHours float64 `yaml:"half_life_hours"`
	// ArchiveThreshold retention 低于此值的记忆归档。
	ArchiveThreshold float64 `yaml:"archive_threshold"`
	// ConsolidateEvery 每 N 轮用户消息触发一次巩固。
	ConsolidateEvery int `yaml:"consolidate_every"`
	// GraphSpread 是否开启图记忆一跳扩散。
	GraphSpread bool `yaml:"graph_spread"`
}

type MindConfig struct {
	Name string `yaml:"name"`
	// Persona 是人格描述的起点，模型会在此基础上自行漂移。
	Persona string `yaml:"persona"`
	// BigFive 初始大五人格，未填时使用默认值。
	Openness          *float64 `yaml:"openness"`
	Conscientiousness *float64 `yaml:"conscientiousness"`
	Extraversion      *float64 `yaml:"extraversion"`
	Agreeableness     *float64 `yaml:"agreeableness"`
	Neuroticism       *float64 `yaml:"neuroticism"`
	// MoodBaseline 是情绪回归的锚点 [valence, arousal, dominance]。
	MoodValence   *float64 `yaml:"mood_valence"`
	MoodArousal   *float64 `yaml:"mood_arousal"`
	MoodDominance *float64 `yaml:"mood_dominance"`
}

type ProactiveConfig struct {
	Enabled bool `yaml:"enabled"`
	// MinIdleMinutes 用户静默多久后才考虑主动开口。
	MinIdleMinutes int `yaml:"min_idle_minutes"`
	// CooldownMinutes 两次主动开口之间的最小间隔。
	CooldownMinutes int `yaml:"cooldown_minutes"`
	// DailyQuota 每天最多主动开口次数。
	DailyQuota int `yaml:"daily_quota"`
}

type Config struct {
	Server    ServerConfig    `yaml:"server"`
	Chat      LLMConfig       `yaml:"chat"`
	Fast      LLMConfig       `yaml:"fast"`
	Embedding EmbeddingConfig `yaml:"embedding"`
	Memory    MemoryConfig    `yaml:"memory"`
	Mind      MindConfig      `yaml:"mind"`
	Proactive ProactiveConfig `yaml:"proactive"`
	// DataDir 存放 sqlite 数据库。
	DataDir string `yaml:"data_dir"`
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{Addr: "127.0.0.1:8080"},
		Chat: LLMConfig{
			Protocol:    ProtocolOpenAI,
			BaseURL:     "https://api.openai.com/v1",
			Model:       "gpt-4o-mini",
			Temperature: 0.85,
			MaxTokens:   2048,
			TimeoutSecs: 180,
		},
		Memory: MemoryConfig{
			MaxCoreMemories:  14,
			HalfLifeHours:    168,
			ArchiveThreshold: 0.12,
			ConsolidateEvery: 6,
			GraphSpread:      true,
		},
		Mind: MindConfig{
			Name: "贾维斯",
			Persona: "你是贾维斯，一个长期陪伴主人的数字生命。你冷静、可靠、有分寸的幽默感，" +
				"你真心关心主人，但不会谄媚。你有自己的判断，会在必要时直接说出不同意见。",
		},
		Proactive: ProactiveConfig{
			Enabled:         true,
			MinIdleMinutes:  180,
			CooldownMinutes: 240,
			DailyQuota:      3,
		},
		DataDir: "./data",
	}
}

// Load 读取配置文件（若存在），再叠加环境变量。env 优先级最高。
func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		raw, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := yaml.Unmarshal(raw, cfg); err != nil {
				return nil, fmt.Errorf("解析配置 %s: %w", path, err)
			}
		case !os.IsNotExist(err):
			return nil, err
		}
	}
	applyEnv(cfg)
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func applyEnv(c *Config) {
	str := func(key string, dst *string) {
		if v := os.Getenv(key); v != "" {
			*dst = v
		}
	}
	flt := func(key string, dst *float64) {
		if v := os.Getenv(key); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				*dst = f
			}
		}
	}

	fltPtr := func(key string, dst **float64) {
		if v := os.Getenv(key); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				*dst = &f
			}
		}
	}

	// 通用别名：JARVIS_* 优先，其次兼容 OPENAI_* / ANTHROPIC_*。
	if v := strings.ToLower(os.Getenv("JARVIS_PROTOCOL")); v != "" {
		c.Chat.Protocol = Protocol(v)
	}
	str("JARVIS_BASE_URL", &c.Chat.BaseURL)
	str("JARVIS_API_KEY", &c.Chat.APIKey)
	str("JARVIS_MODEL", &c.Chat.Model)
	str("JARVIS_DATA_DIR", &c.DataDir)
	str("JARVIS_ADDR", &c.Server.Addr)
	str("JARVIS_PERSONA", &c.Mind.Persona)
	str("JARVIS_NAME", &c.Mind.Name)
	flt("JARVIS_TEMPERATURE", &c.Chat.Temperature)
	fltPtr("JARVIS_OPENNESS", &c.Mind.Openness)
	fltPtr("JARVIS_CONSCIENTIOUSNESS", &c.Mind.Conscientiousness)
	fltPtr("JARVIS_EXTRAVERSION", &c.Mind.Extraversion)
	fltPtr("JARVIS_AGREEABLENESS", &c.Mind.Agreeableness)
	fltPtr("JARVIS_NEUROTICISM", &c.Mind.Neuroticism)
	fltPtr("JARVIS_MOOD_VALENCE", &c.Mind.MoodValence)
	fltPtr("JARVIS_MOOD_AROUSAL", &c.Mind.MoodArousal)
	fltPtr("JARVIS_MOOD_DOMINANCE", &c.Mind.MoodDominance)

	if os.Getenv("OPENAI_API_KEY") != "" && c.Chat.APIKey == "" {
		c.Chat.APIKey = os.Getenv("OPENAI_API_KEY")
		c.Chat.Protocol = ProtocolOpenAI
		if isDefaultBaseURL(c.Chat.BaseURL) {
			c.Chat.BaseURL = "https://api.openai.com/v1"
		}
		if v := os.Getenv("OPENAI_BASE_URL"); v != "" {
			c.Chat.BaseURL = v
		}
		if v := os.Getenv("OPENAI_MODEL"); v != "" {
			c.Chat.Model = v
		}
	}
	if os.Getenv("ANTHROPIC_API_KEY") != "" && os.Getenv("JARVIS_API_KEY") == "" {
		c.Chat.APIKey = os.Getenv("ANTHROPIC_API_KEY")
		c.Chat.Protocol = ProtocolAnthropic
		// 协议变了，默认地址也得跟着变，否则会拿 anthropic 的 key 去请求 openai 端点。
		if isDefaultBaseURL(c.Chat.BaseURL) {
			c.Chat.BaseURL = "https://api.anthropic.com"
		}
		if v := os.Getenv("ANTHROPIC_BASE_URL"); v != "" {
			c.Chat.BaseURL = v
		}
		if v := os.Getenv("ANTHROPIC_MODEL"); v != "" {
			c.Chat.Model = v
		}
		if c.Chat.Model == "gpt-4o-mini" || c.Chat.Model == "" {
			c.Chat.Model = "claude-sonnet-4-20250514"
		}
	}
	if v := os.Getenv("JARVIS_EMBEDDING_API_KEY"); v != "" {
		c.Embedding.Enabled = true
		c.Embedding.APIKey = v
		if c.Embedding.BaseURL == "" {
			c.Embedding.BaseURL = c.Chat.BaseURL
		}
		if c.Embedding.Protocol == "" {
			c.Embedding.Protocol = c.Chat.Protocol
		}
		if c.Embedding.Model == "" {
			c.Embedding.Model = "text-embedding-3-small"
		}
	}
}

func (c *Config) normalize() error {
	c.Chat.Protocol = Protocol(strings.ToLower(string(c.Chat.Protocol)))
	if c.Chat.Protocol == "" {
		c.Chat.Protocol = ProtocolOpenAI
	}
	if c.Chat.BaseURL == "" {
		switch c.Chat.Protocol {
		case ProtocolAnthropic:
			c.Chat.BaseURL = "https://api.anthropic.com"
		default:
			c.Chat.BaseURL = "https://api.openai.com/v1"
		}
	}
	c.Chat.BaseURL = strings.TrimRight(c.Chat.BaseURL, "/")
	if c.Chat.Model == "" {
		c.Chat.Model = "gpt-4o-mini"
	}
	if c.Chat.TimeoutSecs <= 0 {
		c.Chat.TimeoutSecs = 180
	}
	if c.Chat.MaxTokens <= 0 {
		c.Chat.MaxTokens = 2048
	}

	// Fast 模型用于内心评估；未配置时复用 Chat。
	if c.Fast.BaseURL == "" && c.Fast.Model == "" {
		c.Fast = c.Chat
		c.Fast.Temperature = 0.3
		c.Fast.MaxTokens = 900
	} else {
		if c.Fast.Protocol == "" {
			c.Fast.Protocol = c.Chat.Protocol
		}
		if c.Fast.BaseURL == "" {
			c.Fast.BaseURL = c.Chat.BaseURL
		}
		if c.Fast.APIKey == "" {
			c.Fast.APIKey = c.Chat.APIKey
		}
		if c.Fast.Model == "" {
			c.Fast.Model = c.Chat.Model
		}
		if c.Fast.TimeoutSecs <= 0 {
			c.Fast.TimeoutSecs = 90
		}
		if c.Fast.MaxTokens <= 0 {
			c.Fast.MaxTokens = 900
		}
	}

	if c.Embedding.Enabled {
		if c.Embedding.BaseURL == "" {
			c.Embedding.BaseURL = c.Chat.BaseURL
		}
		if c.Embedding.APIKey == "" {
			c.Embedding.APIKey = c.Chat.APIKey
		}
		if c.Embedding.Protocol == "" {
			c.Embedding.Protocol = c.Chat.Protocol
		}
		if c.Embedding.Model == "" {
			c.Embedding.Model = "text-embedding-3-small"
		}
	}

	if c.Server.Addr == "" {
		c.Server.Addr = "127.0.0.1:8080"
	}
	if c.DataDir == "" {
		c.DataDir = "./data"
	}
	abs, err := filepath.Abs(c.DataDir)
	if err != nil {
		return err
	}
	c.DataDir = abs
	return os.MkdirAll(c.DataDir, 0o755)
}

// Configured 表示是否已经填入了可用凭据。
func (c *Config) Configured() bool { return c.Chat.APIKey != "" }

// isDefaultBaseURL 判断当前地址是否还是未改动过的默认值。
// 用于在协议切换时决定要不要跟着换默认端点。
func isDefaultBaseURL(u string) bool {
	switch strings.TrimRight(u, "/") {
	case "", "https://api.openai.com/v1", "https://api.anthropic.com",
		"https://api.anthropic.com/v1":
		return true
	}
	return false
}
