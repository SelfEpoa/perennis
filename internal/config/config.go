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

	// ReasoningEffort 是推理强度：""/off（默认，不发该参数）、minimal/low/medium/high/xhigh/max。
	// OpenAI 协议映射到 reasoning_effort；Anthropic 协议映射到 thinking.budget_tokens。
	ReasoningEffort string `yaml:"reasoning_effort"`
	// ThinkingMode 是 Anthropic 专用的 thinking.type：留空表示按 reasoning_effort 推导，
	// 也可显式设成 disabled / enabled / adaptive / between_tools。
	ThinkingMode string `yaml:"thinking_mode"`
	// ThinkingBudget 是 Anthropic thinking.budget_tokens 的显式值；0 表示按 reasoning_effort 推导。
	// 它与 ThinkingMode 分开：adaptive 不要预算，而 enabled 必须有预算。
	ThinkingBudget int `yaml:"thinking_budget"`
	// AnthropicEffort 是 Anthropic output_config.effort 的显式值
	// （minimal/low/medium/high/xhigh/max）；留空表示按 reasoning_effort 推导。
	// 这是另一个旋钮：budget_tokens 决定「想多久」，effort 决定「想多深」。
	AnthropicEffort string `yaml:"anthropic_effort"`
	// FollowChat 表示「辅助模型跟随主模型」：勾上时 Fast 整体等于 Chat
	// （只保留更轻的温度/输出长度/超时）。
	//
	// 关掉后 Fast 就是一个**完全独立的端点**：自己的协议、地址、API Key、模型，
	// 于是「对话用贵的大模型、内心评估与记忆编码用便宜的小模型」这种
	// 功能分离才真的能配出来（两家的 Key 往往不是同一个）。
	//
	// 默认值与历史兼容：老config里没写 fast 段时 FollowChat=true，行为不变；
	// 写了独立 fast 段的，归一化时会自动当作独立（见 syncFast）。
	FollowChat bool `yaml:"follow_chat"`
	// MaxRetries 是失败后的最大重试次数（不含首次请求）。0 表示不重试。
	MaxRetries int `yaml:"max_retries"`
	// RetryIntervalMS 是两次重试之间的固定间隔，单位毫秒，默认 0（立刻重试）。
	RetryIntervalMS int `yaml:"retry_interval_ms"`
	// MaxRounds 是单轮对话里允许的工具调用轮数上限。
	// 调大后模型可以做更多轮尝试（例如连续跑几条命令），代价是更慢、更费 token。
	MaxRounds int `yaml:"max_rounds"`
	// Modalities 声明这个模型支持的输入模态（text 恒为支持）。
	// 可选：image / audio / video。选了哪个，就注册对应的媒体工具。
	Modalities []string `yaml:"modalities"`
}

// 推理强度取值。
//
// OpenAI 协议的 reasoning_effort 官方枚举是：
// none / minimal / low / medium / high / xhigh / max（见 openai-python 的
// ReasoningEffort 类型）。Anthropic 的 output_config.effort 是：
// low / medium / high / xhigh / max，另外还有 thinking.type 的
// disabled / enabled(budget_tokens) / adaptive / between_tools。
//
// 这里统一成一套：off(=none，不发参数) / minimal / low / medium / high / xhigh / max，
// 以及两个前缀风格的特殊值：adaptive（Anthropic 专用，让模型自己决定）与
// between_tools（Anthropic 专用，工具间穿插思考）。
const (
	ReasoningOff          = ""
	ReasoningNone         = "none"
	ReasoningMinimal      = "minimal"
	ReasoningLow          = "low"
	ReasoningMedium       = "medium"
	ReasoningHigh         = "high"
	ReasoningXHigh        = "xhigh"
	ReasoningMax          = "max"
	ReasoningAdaptive     = "adaptive"
	ReasoningBetweenTools = "between_tools"
)

// Level 是一个推理强度选项（值 + 中文说明）。
type Level struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ReasoningLevels 是给界面下拉用的全集（兼容旧前端）。
var ReasoningLevels = []Level{
	{ReasoningOff, "关闭（不发该参数）"},
	{ReasoningMinimal, "minimal · 最少思考"},
	{ReasoningLow, "low · 低"},
	{ReasoningMedium, "medium · 中"},
	{ReasoningHigh, "high · 高"},
	{ReasoningXHigh, "xhigh · 超高"},
	{ReasoningMax, "max · 最高"},
	{ReasoningAdaptive, "adaptive · 由模型自己决定（Anthropic）"},
	{ReasoningBetweenTools, "between_tools · 工具间也思考（Anthropic）"},
}

// ReasoningLevelsOpenAI 是 OpenAI 协议下真实存在的 reasoning_effort 取值。
// adaptive / between_tools 在 OpenAI 协议里不存在，不能放进下拉框，
// 否则用户选了它、请求被静默丢掉，界面上却显示已生效。
var ReasoningLevelsOpenAI = []Level{
	{ReasoningOff, "关闭（不发 reasoning_effort）"},
	{ReasoningNone, "none · 不思考"},
	{ReasoningMinimal, "minimal · 最少思考"},
	{ReasoningLow, "low · 低"},
	{ReasoningMedium, "medium · 中"},
	{ReasoningHigh, "high · 高"},
	{ReasoningXHigh, "xhigh · 超高"},
	{ReasoningMax, "max · 最高"},
}

// ReasoningLevelsAnthropic 是 Anthropic 协议下的思考强度（决定 budget_tokens 档位）。
// adaptive / between_tools 是 thinking.type 的取值，单独放在 ThinkingModes 里，
// 不再混进「强度」这一栏——它们是模式，不是强度。
var ReasoningLevelsAnthropic = []Level{
	{ReasoningOff, "关闭（不发 thinking）"},
	{ReasoningMinimal, "minimal · 预算 1k"},
	{ReasoningLow, "low · 预算 2k"},
	{ReasoningMedium, "medium · 预算 4k"},
	{ReasoningHigh, "high · 预算 8k"},
	{ReasoningXHigh, "xhigh · 预算 16k"},
	{ReasoningMax, "max · 预算 32k"},
}

// ThinkingModes 是 Anthropic thinking.type 的可选模式。
//
// 只有三个：enabled / adaptive / disabled。
// between_tools 虽然 SDK 里有这个值，但它不是一个用户能理解的「模式」，
// 摆在界面上只会让人迷惑，所以不进下拉（后端的归一化仍认它，老配置不会失效）。
var ThinkingModes = []Level{
	{"enabled", "enabled · 固定预算思考"},
	{"adaptive", "adaptive · 由模型自己决定"},
	{"disabled", "disabled · 显式关闭"},
}

// AnthropicEfforts 是 output_config.effort 的官方枚举。
//
// 没有「跟随」这一项：Anthropic 协议下不再有「推理级别」栏目，
// 思考深度就是它自己的旋钮，留空意味着「不指定、交给模型默认」。
var AnthropicEfforts = []Level{
	{"", "不指定（模型默认）"},
	{"low", "low · 轻度"},
	{"medium", "medium · 中等"},
	{"high", "high · 深度"},
	{"xhigh", "xhigh · 超深度"},
	{"max", "max · 最大"},
}

// 模态取值。
const (
	ModalityText  = "text"
	ModalityImage = "image"
	ModalityAudio = "audio"
	ModalityVideo = "video"
)

// DefaultMaxRounds 是单轮对话的工具调用轮次默认上限。
//
// 为什么需要一个上限：模型在循环里反复调工具会把一轮聊天拖很久、烧很多 token，
// 必须有一个硬边界。但它又是个业务参数——需要多步排错的人希望调大，
// 所以在设置里暴露给用户，而不是写死在代码里。
const DefaultMaxRounds = 8

// SupportsModality 判断模型是否声明支持某个模态。text 恒为 true。
func (c LLMConfig) SupportsModality(m string) bool {
	if m == ModalityText {
		return true
	}
	for _, x := range c.Modalities {
		if strings.TrimSpace(x) == m {
			return true
		}
	}
	return false
}

// ToolsConfig 是内置工具的开关与运行环境。
type ToolsConfig struct {
	// EnableBash 是否向模型暴露 bash（命令执行）能力。
	EnableBash bool `yaml:"enable_bash"`
	// Shell 是首选 shell id；留空按平台自动选择。
	// Windows: windows-pwsh > windows-powershell > cmd > git-bash；
	// macOS/Linux: bash > zsh > sh。
	Shell string `yaml:"shell"`
	// WorkDir 是命令的默认工作目录，留空则用进程当前目录。
	WorkDir string `yaml:"work_dir"`
	// BashTimeoutSecs 是单条命令的默认超时。
	BashTimeoutSecs int `yaml:"bash_timeout_secs"`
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
	Tools     ToolsConfig     `yaml:"tools"`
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
			MaxRounds:   DefaultMaxRounds,
		},
		Memory: MemoryConfig{
			MaxCoreMemories:  14,
			HalfLifeHours:    168,
			ArchiveThreshold: 0.12,
			ConsolidateEvery: 6,
			GraphSpread:      true,
		},
		Tools: ToolsConfig{
			EnableBash:      true,
			BashTimeoutSecs: 120,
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
	num := func(key string, dst *int) {
		if v := os.Getenv(key); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				*dst = n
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
	if v := os.Getenv("JARVIS_REASONING_EFFORT"); v != "" {
		c.Chat.ReasoningEffort = v
	}
	// 两个 Anthropic 专用旋钮也允许用环境变量覆盖。
	if v := os.Getenv("JARVIS_THINKING_MODE"); v != "" {
		c.Chat.ThinkingMode = v
	}
	if v := os.Getenv("JARVIS_ANTHROPIC_EFFORT"); v != "" {
		c.Chat.AnthropicEffort = v
	}
	num("JARVIS_THINKING_BUDGET", &c.Chat.ThinkingBudget)
	num("JARVIS_MAX_RETRIES", &c.Chat.MaxRetries)
	num("JARVIS_RETRY_INTERVAL_MS", &c.Chat.RetryIntervalMS)
	num("JARVIS_MAX_ROUNDS", &c.Chat.MaxRounds)
	if v := os.Getenv("JARVIS_TOOL_SHELL"); v != "" {
		c.Tools.Shell = v
	}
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

// Normalize 归一化配置字段（界面上改完配置后重新走一遍）。
func Normalize(c *Config) error { return c.normalize() }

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

	// Fast 是辅助模型（内心评估 / 记忆编码 / 会话摘要），
	// 它与 Chat 是**两个可以完全独立的端点**：各自协议、地址、API Key、模型。
	//
	// 历史兼容：老 config 里没有 fast 段（BaseURL 与 Model 都空）时，
	// 默认 FollowChat=true，行为等价于旧版的「复制一份 Chat」。
	if c.Fast.BaseURL == "" && c.Fast.Model == "" && c.Fast.APIKey == "" {
		c.Fast.FollowChat = true
	}
	c.syncFast()
	if c.Fast.TimeoutSecs <= 0 {
		c.Fast.TimeoutSecs = 90
	}
	if c.Fast.MaxTokens <= 0 {
		c.Fast.MaxTokens = 900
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

	// 推理强度与重试参数的归一化。
	c.Chat.normalizeTuning(true)
	// Fast 的推理旋钮与模态是**独立的一套**：辅助模型未必是同一个模型
	// （大模型对话 + 小模型做摘要是最常见的配法），推理级别、思考预算、
	// 最大输出、多模态能力都各管各的，绝不能拿 Chat 的值套上去。
	c.Fast.normalizeTuning(false)
	if c.Chat.MaxRetries < 0 {
		c.Chat.MaxRetries = 0
	}
	// 重试次数不设上限：用户可能就是要它死磕一个不稳定的端点。
	// 唯一的保护是行为上的（4xx 不重试），而不是把数字截掉。
	if c.Chat.RetryIntervalMS < 0 {
		c.Chat.RetryIntervalMS = 0
	}
	if c.Chat.RetryIntervalMS > 60000 {
		c.Chat.RetryIntervalMS = 60000
	}
	// 工具轮数上限：默认 8。
	// 不设上限：需要多步排错的人可能就是要它一直试下去，截断只会让人莫名其妙。
	// 唯一的下界是 1（0 或负数视为未配置）。
	if c.Chat.MaxRounds <= 0 {
		c.Chat.MaxRounds = DefaultMaxRounds
	}

	if c.Tools.BashTimeoutSecs <= 0 {
		c.Tools.BashTimeoutSecs = 120
	}
	if c.Tools.BashTimeoutSecs > 1800 {
		c.Tools.BashTimeoutSecs = 1800
	}
	c.Tools.Shell = strings.ToLower(strings.TrimSpace(c.Tools.Shell))
	return os.MkdirAll(c.DataDir, 0o755)
}

// Configured 表示是否已经填入了可用凭据。
func (c *Config) Configured() bool { return c.Chat.APIKey != "" }

// FollowChat 在 Chat 被改动后，把「跟随型」的辅助端点同步到新值。
//
// 这是「保存成 anthropic 后发消息仍然走 OpenAI」的根因位置：
// 界面能改的只有 Chat，但内心评估、记忆编码、会话摘要用的都是 Fast。
// 如果 Fast 是跟随型的（或没单独配过），不同步的话，主对话已经切到
// /v1/messages，辅助请求还打在老 OpenAI 端点上——用户看到的就是「切了协议没用」。
//
// 注意：**独立配置的 Fast（FollowChat=false）绝不被动**，那才是
// 「chat 与 fast 用不同供应商、不同 Key」的功能分离。
// oldChat 参数保留是为了向后兼容已有的函数签名。
func (c *Config) FollowChat(oldChat LLMConfig) {
	_ = oldChat
	if !c.Fast.FollowChat {
		// 独立端点也要有个 TTL：Embedding 的地址/Key 是从 Chat 推导的话，
		// 跟着换就行（向量模型通常和对话模型是同一家）。
		if c.Embedding.Enabled && derivedFrom(LLMConfig{
			Protocol: c.Embedding.Protocol,
			BaseURL:  c.Embedding.BaseURL,
			APIKey:   c.Embedding.APIKey,
			Model:    c.Embedding.Model,
		}, oldChat) {
			c.Embedding.Protocol = c.Chat.Protocol
			c.Embedding.BaseURL = c.Chat.BaseURL
			c.Embedding.APIKey = c.Chat.APIKey
		}
		return
	}
	keepTemp, keepMax, keepTimeout := c.Fast.Temperature, c.Fast.MaxTokens, c.Fast.TimeoutSecs
	c.Fast = c.Chat
	c.Fast.FollowChat = true
	c.Fast.Temperature, c.Fast.MaxTokens, c.Fast.TimeoutSecs = keepTemp, keepMax, keepTimeout
	if c.Fast.Temperature <= 0 {
		c.Fast.Temperature = 0.3
	}
	if c.Fast.MaxTokens <= 0 {
		c.Fast.MaxTokens = 900
	}
	if c.Fast.TimeoutSecs <= 0 {
		c.Fast.TimeoutSecs = 90
	}
	// 推理旋钮与模态**不保留**：跟随就是跟随，详见 syncFast 的注释。
	// 保留会让界面显示「跟随主模型」而实际发出去的是上一次独立配置的旧值。
}

// syncFast 在归一化阶段处理「跟随 / 独立」两种形态。
//
// FollowChat=true：Fast 整体等于 Chat（同一个模型，推理/思考/模态理应一致），
// 但**最大输出、温度、超时保持辅助自己的轻量值**——
// 内心评估只要一两句话，用主对话的 16k 输出纯属浪费。
//
// FollowChat=false：Fast 是独立端点，缺字段从 Chat 补齐（只改了一半也能跑），
// 但已经写好的协议 / 地址 / Key / 模型 / **推理旋钮 / 最大输出 / 模态**
// 永远不会被后续的 Chat 改动覆盖——因为它们很可能压根不是同一个模型。
func (c *Config) syncFast() {
	if !c.Fast.FollowChat {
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
		return
	}
	keepTemp := c.Fast.Temperature
	keepMax := c.Fast.MaxTokens
	keepTimeout := c.Fast.TimeoutSecs
	c.Fast = c.Chat
	c.Fast.FollowChat = true
	// 跟随 = 端点的全部旋钮都等于 Chat：协议、地址、Key、模型，
	// 以及**推理级别 / 思考模式 / 思考预算 / 思考深度 / 模态**。
	//
	// 这一点以前是错的：那时还"贴心地"保留了 Fast 上残留的推理旋钮，
	// 于是界面上显示「跟随主模型」、实际发出去的推理级别却是上一次独立配置
	// 留下的 low。用户完全无从发现——设置里根本不显示这个值。
	// 要独立就切到「独立配置」，那才是两套旋钮各归各的地方。
	//
	// 只有三个「辅助请求该有多轻」的值继续保留自己的：
	// 内心评估只要一两句话，用主对话的温度和 16k 输出纯属浪费额度。
	if keepTemp > 0 {
		c.Fast.Temperature = keepTemp
	} else {
		c.Fast.Temperature = 0.3
	}
	if keepMax > 0 {
		c.Fast.MaxTokens = keepMax
	} else {
		c.Fast.MaxTokens = 900
	}
	if keepTimeout > 0 {
		c.Fast.TimeoutSecs = keepTimeout
	}
}

// normalizeTuning 归一化「模型行为」那一组旋钮：推理级别、思考三旋钮、多模态。
//
// 抽出来是因为 Chat 与 Fast 各有一套：两边的模型往往不是同一个，
// 推理能力、上下文、支持的模态都不一样。把 Chat 的值直接套给 Fast，
// 会出现「主模型支持图片、小模型不支持」这种一定会 400 的配置。
//
// isChat 只影响一个地方：Chat 非法取值一律归零（即「不发该参数」），
// Fast 也一样——但 Fast 的预算上限要用 Fast 自己的 MaxTokens 校。
func (c *LLMConfig) normalizeTuning(isChat bool) {
	_ = isChat
	switch strings.ToLower(strings.TrimSpace(c.ReasoningEffort)) {
	case "off", "disabled", "0", "":
		c.ReasoningEffort = ReasoningOff
	case "none":
		c.ReasoningEffort = ReasoningNone
	case "minimal", "1":
		c.ReasoningEffort = ReasoningMinimal
	case "low", "2":
		c.ReasoningEffort = ReasoningLow
	case "medium", "3", "mid", "default":
		c.ReasoningEffort = ReasoningMedium
	case "high", "4":
		c.ReasoningEffort = ReasoningHigh
	case "xhigh", "5", "x-high", "extra-high":
		c.ReasoningEffort = ReasoningXHigh
	case "max", "6", "maximum":
		c.ReasoningEffort = ReasoningMax
	case "adaptive":
		c.ReasoningEffort = ReasoningAdaptive
	case "between_tools", "between-tools":
		c.ReasoningEffort = ReasoningBetweenTools
	default:
		c.ReasoningEffort = ReasoningOff
	}

	// Anthropic 专用的两个旋钮：只保留合法值，非法一律归于「跟随推理级别」。
	switch strings.ToLower(strings.TrimSpace(c.ThinkingMode)) {
	case "enabled", "adaptive", "between_tools", "disabled":
		c.ThinkingMode = strings.ToLower(strings.TrimSpace(c.ThinkingMode))
	default:
		c.ThinkingMode = ""
	}
	switch strings.ToLower(strings.TrimSpace(c.AnthropicEffort)) {
	case "low", "medium", "high", "xhigh", "max":
		c.AnthropicEffort = strings.ToLower(strings.TrimSpace(c.AnthropicEffort))
	default:
		c.AnthropicEffort = ""
	}
	// 预算必须 ≥1024 且小于**这同一个端点**的 max_tokens；不满足就当没设。
	// 用 Chat 的 MaxTokens 来校 Fast 的预算，会把一个本来合法的预算清掉。
	if c.ThinkingBudget < 1024 || c.ThinkingBudget >= c.MaxTokens {
		c.ThinkingBudget = 0
	}

	// 模态：只保留合法值，text 永远在内，去重。
	mods := []string{ModalityText}
	seen := map[string]bool{ModalityText: true}
	for _, m := range c.Modalities {
		m = strings.ToLower(strings.TrimSpace(m))
		switch m {
		case ModalityImage, ModalityAudio, ModalityVideo:
			if !seen[m] {
				seen[m] = true
				mods = append(mods, m)
			}
		}
	}
	c.Modalities = mods
}

// FastIndependent 表示辅助端点是不是真正独立的（有自己的地址与 Key）。
func (c *Config) FastIndependent() bool {
	return !c.Fast.FollowChat && c.Fast.BaseURL != "" && c.Fast.APIKey != ""
}

// derivedFrom 判断 aux 是否「跟 old 一致到可以认为是从它推导出来的」。
// 空值也算跟随（未配置的字段本来就是从 Chat 填的）。
func derivedFrom(aux, old LLMConfig) bool {
	same := func(a, b string) bool { return a == "" || a == b }
	return same(string(aux.Protocol), string(old.Protocol)) &&
		same(aux.BaseURL, old.BaseURL) &&
		same(aux.APIKey, old.APIKey) &&
		same(aux.Model, old.Model)
}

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
