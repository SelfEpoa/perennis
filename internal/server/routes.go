package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/agent"
	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/memory"
	"github.com/jarvis-agent/jarvis/internal/mind"
	"github.com/jarvis-agent/jarvis/internal/shell"
	"github.com/jarvis-agent/jarvis/internal/store"
)

type Server struct {
	cfg       *config.Config
	db        *store.DB
	mem       *memory.Engine
	mind      *mind.Repo
	agent     *agent.Agent
	scheduler *agent.Scheduler
	hub       *Hub
	assets    fs.FS
}

func New(cfg *config.Config, db *store.DB, mem *memory.Engine, mr *mind.Repo,
	a *agent.Agent, sch *agent.Scheduler, hub *Hub, assets fs.FS) *Server {
	return &Server{cfg: cfg, db: db, mem: mem, mind: mr, agent: a, scheduler: sch, hub: hub, assets: assets}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/config", s.getConfig)
	mux.HandleFunc("PUT /api/config", s.putConfig)
	mux.HandleFunc("POST /api/config/test", s.testConfig)
	// 远端模型列表：直接问供应商支持哪些模型，不用用户自己去翻文档。
	mux.HandleFunc("GET /api/models", s.listModels)
	mux.HandleFunc("POST /api/models", s.listModels)

	mux.HandleFunc("GET /api/sessions", s.listSessions)
	mux.HandleFunc("POST /api/sessions", s.createSession)
	mux.HandleFunc("GET /api/sessions/{id}", s.getSession)
	mux.HandleFunc("PATCH /api/sessions/{id}", s.patchSession)
	mux.HandleFunc("DELETE /api/sessions/{id}", s.deleteSession)

	mux.HandleFunc("POST /api/chat", s.chat)
	// 进行中快照：刷新 / 切回会话时用它恢复流式界面。
	mux.HandleFunc("GET /api/live", s.getLive)

	// 附件上传：只存文件到本地，返回元数据；聊天请求只带元数据。
	mux.HandleFunc("POST /api/uploads", s.upload)
	// 附件回源：图片直接在线预览，其他类型按下载处理。
	mux.HandleFunc("GET /api/uploads/{name}", s.serveUpload)

	mux.HandleFunc("GET /api/mind", s.getMind)
	mux.HandleFunc("PUT /api/mind", s.putMind)
	mux.HandleFunc("GET /api/mind/history", s.mindHistory)

	mux.HandleFunc("GET /api/memories", s.listMemories)
	mux.HandleFunc("POST /api/memories", s.createMemory)
	mux.HandleFunc("PATCH /api/memories/{id}", s.updateMemory)
	mux.HandleFunc("DELETE /api/memories/{id}", s.deleteMemory)
	mux.HandleFunc("GET /api/memories/search", s.searchMemories)
	mux.HandleFunc("GET /api/memories/stats", s.memoryStats)
	mux.HandleFunc("GET /api/memories/decay", s.memoryDecay)
	mux.HandleFunc("GET /api/memories/graph", s.memoryGraph)
	mux.HandleFunc("GET /api/memories/export", s.exportMemories)
	mux.HandleFunc("POST /api/memories/import", s.importMemories)
	mux.HandleFunc("POST /api/memories/consolidate", s.consolidate)

	mux.HandleFunc("POST /api/proactive/trigger", s.triggerProactive)

	mux.HandleFunc("GET /ws", s.hub.HandleWS)

	// 静态资源
	// 静态资源。注意要用 wrapSPA 保护 /api/ 与 /ws：
	// Go 1.22+ 的 ServeMux 在没有精确匹配时会落到 "/"，
	// 如果这里直接挂 SPA，一个写错的 API 路径（比如方法不匹配）
	// 就会返回 200 + HTML，客户端解析 JSON 失败但不报错，极难排查。
	mux.Handle("/", spaGuard(s.staticHandler()))

	return recoverMW(logging(mux))
}

// ---------- health / config ----------

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"ok":       true,
		"name":     s.cfg.Mind.Name,
		"model":    s.cfg.Chat.Model,
		"protocol": s.cfg.Chat.Protocol,
		"clients":  s.hub.Count(),
		"memories": s.memCount(r.Context()),
	})
}

func (s *Server) memCount(ctx context.Context) int {
	st, err := s.mem.Stats(ctx)
	if err != nil {
		return 0
	}
	return st.Total
}

// configView 是暴露给前端的配置视图（API Key 打码）。
type configView struct {
	Protocol       string  `json:"protocol"`
	BaseURL        string  `json:"base_url"`
	Model          string  `json:"model"`
	Temperature    float64 `json:"temperature"`
	MaxTokens      int     `json:"max_tokens"`
	HasKey         bool    `json:"has_key"`
	KeyHint        string  `json:"key_hint"`
	FastModel      string  `json:"fast_model"`
	Embedding      bool    `json:"embedding_enabled"`
	EmbeddingModel string  `json:"embedding_model"`
	DataDir        string  `json:"data_dir"`
	Name           string  `json:"name"`
	Persona        string  `json:"persona"`
	Proactive      bool    `json:"proactive_enabled"`
	ProactiveIdle  int     `json:"proactive_idle_minutes"`

	// 辅助模型（内心评估 / 记忆编码 / 摘要）的完整视图。
	// 它与主对话是两个独立端点：不同供应商、不同 Key、不同模型都能配。
	FastFollowChat  bool    `json:"fast_follow_chat"`
	FastProtocol    string  `json:"fast_protocol"`
	FastBaseURL     string  `json:"fast_base_url"`
	FastHasKey      bool    `json:"fast_has_key"`
	FastKeyHint     string  `json:"fast_key_hint"`
	FastTemperature float64 `json:"fast_temperature"`
	FastMaxTokens   int     `json:"fast_max_tokens"`
	FastActiveModel string  `json:"fast_active_model"`
	FastActiveURL   string  `json:"fast_active_url"`
	// Fast 的推理旋钮与模态是**独立一套**：它往往不是同一个模型，
	// 推理能力、上下文长度、能看的模态都可能不一样。
	FastReasoningEffort string   `json:"fast_reasoning_effort"`
	FastThinkingMode    string   `json:"fast_thinking_mode"`
	FastThinkingBudget  int      `json:"fast_thinking_budget"`
	FastAnthropicEffort string   `json:"fast_anthropic_effort"`
	FastModalities      []string `json:"fast_modalities"`

	// 推理强度与重试
	ReasoningEffort string `json:"reasoning_effort"`
	MaxRetries      int    `json:"max_retries"`
	RetryIntervalMS int    `json:"retry_interval_ms"`
	// MaxRounds 是单轮对话的工具轮数上限（用户可调）。
	MaxRounds int `json:"max_rounds"`

	// Anthropic 专用的两个旋钮（OpenAI 协议下前端会隐藏它们）。
	ThinkingMode    string `json:"thinking_mode"`
	ThinkingBudget  int    `json:"thinking_budget"`
	AnthropicEffort string `json:"anthropic_effort"`

	// 多模态与工具
	Modalities []string `json:"modalities"`
	EnableBash bool     `json:"enable_bash"`
	ToolShell  string   `json:"tool_shell"`
	// Shells 是当前平台的 shell 目录，供前端下拉展示可用项。
	Shells []shell.Option `json:"shells"`
	// ShellEffective 是实际会用的 shell id；ShellFallback 表示配置的那个
	// 不可用、已经回退到别的了——不告诉用户的话，他配了 pwsh7 没生效只会以为坏了。
	ShellEffective string `json:"tool_shell_effective"`
	ShellFallback  bool   `json:"tool_shell_fallback"`
	// ReasoningLevels 是推理强度下拉的全集（兼容旧前端）。
	ReasoningLevels []config.Level `json:"reasoning_levels"`
	// ReasoningByProtocol 是**按协议分组**的选项。前端就靠它决定显示哪些控件：
	// OpenAI 只有「推理级别」；Anthropic 才有「思考模式 + 预算 + effort」。
	ReasoningByProtocol map[string]reasoningGroup `json:"reasoning_by_protocol"`
	// ThinkingModes / Efforts 是 Anthropic 专属下拉的全集。
	ThinkingModes []config.Level `json:"thinking_modes"`
	Efforts       []config.Level `json:"efforts"`
}

// reasoningGroup 描述一个协议下可用的推理控件。
type reasoningGroup struct {
	// Levels 是该协议下有效的强度值。
	Levels []config.Level `json:"levels"`
	// SupportsThinkingMode 表示是否支持 thinking.type（Anthropic 专属）。
	SupportsThinkingMode bool `json:"supports_thinking_mode"`
	// SupportsEffort 表示是否支持 output_config.effort（Anthropic 专属）。
	SupportsEffort bool `json:"supports_effort"`
	// DefaultBaseURL / DefaultModel 用于切协议时给默认值。
	DefaultBaseURL string `json:"default_base_url"`
}

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	// 每次请求都重新探测：用户可能刚装完 pwsh / bash，进程却已经跑了一整天。
	shellCat := agent.ShellsInfo(s.cfg.Tools.Shell)
	writeJSON(w, 200, configView{
		Protocol:       string(s.cfg.Chat.Protocol),
		BaseURL:        s.cfg.Chat.BaseURL,
		Model:          s.cfg.Chat.Model,
		Temperature:    s.cfg.Chat.Temperature,
		MaxTokens:      s.cfg.Chat.MaxTokens,
		HasKey:         s.cfg.Chat.APIKey != "",
		KeyHint:        maskKey(s.cfg.Chat.APIKey),
		FastModel:      s.cfg.Fast.Model,
		Embedding:      s.cfg.Embedding.Enabled,
		EmbeddingModel: s.cfg.Embedding.Model,
		DataDir:        s.cfg.DataDir,
		Name:           s.cfg.Mind.Name,
		Persona:        s.cfg.Mind.Persona,
		Proactive:      s.cfg.Proactive.Enabled,
		ProactiveIdle:  s.cfg.Proactive.MinIdleMinutes,

		FastFollowChat:  s.cfg.Fast.FollowChat,
		FastProtocol:    string(s.cfg.Fast.Protocol),
		FastBaseURL:     s.cfg.Fast.BaseURL,
		FastHasKey:      s.cfg.Fast.APIKey != "",
		FastKeyHint:     maskKey(s.cfg.Fast.APIKey),
		FastTemperature: s.cfg.Fast.Temperature,
		FastMaxTokens:   s.cfg.Fast.MaxTokens,
		// 实际生效的端点：跟随模式下就是 Chat 的，否则是 Fast 自己的。
		// 界面用它告诉用户「辅助请求现在到底打在哪」。
		FastActiveModel:     s.cfg.Fast.Model,
		FastActiveURL:       s.cfg.Fast.BaseURL,
		FastReasoningEffort: s.cfg.Fast.ReasoningEffort,
		FastThinkingMode:    s.cfg.Fast.ThinkingMode,
		FastThinkingBudget:  s.cfg.Fast.ThinkingBudget,
		FastAnthropicEffort: s.cfg.Fast.AnthropicEffort,
		FastModalities:      s.cfg.Fast.Modalities,

		ReasoningEffort: s.cfg.Chat.ReasoningEffort,
		MaxRetries:      s.cfg.Chat.MaxRetries,
		RetryIntervalMS: s.cfg.Chat.RetryIntervalMS,
		MaxRounds:       s.cfg.Chat.MaxRounds,
		ThinkingMode:    s.cfg.Chat.ThinkingMode,
		ThinkingBudget:  s.cfg.Chat.ThinkingBudget,
		AnthropicEffort: s.cfg.Chat.AnthropicEffort,
		Modalities:      s.cfg.Chat.Modalities,
		EnableBash:      s.cfg.Tools.EnableBash,
		ToolShell:       s.cfg.Tools.Shell,
		Shells:          shellCat.Choices,
		ShellEffective:  shellCat.EffectiveID,
		ShellFallback:   shellCat.Fallback,
		ReasoningLevels: config.ReasoningLevels,
		ReasoningByProtocol: map[string]reasoningGroup{
			string(config.ProtocolOpenAI): {
				Levels:         config.ReasoningLevelsOpenAI,
				DefaultBaseURL: "https://api.openai.com/v1",
			},
			string(config.ProtocolAnthropic): {
				Levels:               config.ReasoningLevelsAnthropic,
				SupportsThinkingMode: true,
				SupportsEffort:       true,
				DefaultBaseURL:       "https://api.anthropic.com",
			},
		},
		ThinkingModes: config.ThinkingModes,
		Efforts:       config.AnthropicEfforts,
	})
}

type configPatch struct {
	Protocol      string   `json:"protocol"`
	BaseURL       string   `json:"base_url"`
	APIKey        string   `json:"api_key"`
	Model         string   `json:"model"`
	Temperature   *float64 `json:"temperature"`
	MaxTokens     *int     `json:"max_tokens"`
	Name          *string  `json:"name"`
	Persona       *string  `json:"persona"`
	Proactive     *bool    `json:"proactive_enabled"`
	ProactiveIdle *int     `json:"proactive_idle_minutes"`

	ReasoningEffort *string   `json:"reasoning_effort"`
	MaxRetries      *int      `json:"max_retries"`
	RetryIntervalMS *int      `json:"retry_interval_ms"`
	MaxRounds       *int      `json:"max_rounds"`
	ThinkingMode    *string   `json:"thinking_mode"`
	ThinkingBudget  *int      `json:"thinking_budget"`
	AnthropicEffort *string   `json:"anthropic_effort"`
	Modalities      *[]string `json:"modalities"`
	EnableBash      *bool     `json:"enable_bash"`
	ToolShell       *string   `json:"tool_shell"`

	// 辅助模型（内心评估 / 记忆编码 / 摘要）。它与主对话是**两个独立端点**：
	// 可以完全不同的供应商与 API Key，也可以直接跟随主对话。
	FastFollowChat  *bool    `json:"fast_follow_chat"`
	FastProtocol    *string  `json:"fast_protocol"`
	FastBaseURL     *string  `json:"fast_base_url"`
	FastAPIKey      *string  `json:"fast_api_key"`
	FastModel       *string  `json:"fast_model"`
	FastTemperature *float64 `json:"fast_temperature"`
	FastMaxTokens   *int     `json:"fast_max_tokens"`
	// Fast 的推理旋钮与模态：**与 Chat 完全独立**，因为它很可能是另一个模型。
	FastReasoningEffort *string   `json:"fast_reasoning_effort"`
	FastThinkingMode    *string   `json:"fast_thinking_mode"`
	FastThinkingBudget  *int      `json:"fast_thinking_budget"`
	FastAnthropicEffort *string   `json:"fast_anthropic_effort"`
	FastModalities      *[]string `json:"fast_modalities"`
	ClearFastAPIKey     *bool     `json:"clear_fast_api_key"`
	ClearChatAPIKey     *bool     `json:"clear_chat_api_key"`
}

func (s *Server) putConfig(w http.ResponseWriter, r *http.Request) {
	var p configPatch
	if err := readJSON(r, &p); err != nil {
		writeErr(w, 400, "请求体解析失败: "+err.Error())
		return
	}
	if p.Protocol != "" {
		proto := config.Protocol(strings.ToLower(p.Protocol))
		if proto != config.ProtocolOpenAI && proto != config.ProtocolAnthropic {
			writeErr(w, 400, "protocol 只能是 openai 或 anthropic")
			return
		}
		s.cfg.Chat.Protocol = proto
	}
	if p.BaseURL != "" {
		s.cfg.Chat.BaseURL = strings.TrimRight(p.BaseURL, "/")
	}
	if p.APIKey != "" {
		s.cfg.Chat.APIKey = p.APIKey
	}
	if p.Model != "" {
		s.cfg.Chat.Model = p.Model
	}
	if p.Temperature != nil {
		s.cfg.Chat.Temperature = *p.Temperature
	}
	if p.MaxTokens != nil {
		s.cfg.Chat.MaxTokens = *p.MaxTokens
	}
	if p.Name != nil && strings.TrimSpace(*p.Name) != "" {
		s.cfg.Mind.Name = strings.TrimSpace(*p.Name)
	}
	if p.Persona != nil {
		s.cfg.Mind.Persona = *p.Persona
	}
	if p.Proactive != nil {
		s.cfg.Proactive.Enabled = *p.Proactive
	}
	if p.ProactiveIdle != nil && *p.ProactiveIdle > 0 {
		s.cfg.Proactive.MinIdleMinutes = *p.ProactiveIdle
	}
	if p.ReasoningEffort != nil {
		s.cfg.Chat.ReasoningEffort = *p.ReasoningEffort
	}
	if p.MaxRetries != nil {
		s.cfg.Chat.MaxRetries = *p.MaxRetries
	}
	if p.RetryIntervalMS != nil {
		s.cfg.Chat.RetryIntervalMS = *p.RetryIntervalMS
	}
	if p.MaxRounds != nil {
		s.cfg.Chat.MaxRounds = *p.MaxRounds
	}
	if p.ThinkingMode != nil {
		s.cfg.Chat.ThinkingMode = *p.ThinkingMode
	}
	if p.ThinkingBudget != nil {
		s.cfg.Chat.ThinkingBudget = *p.ThinkingBudget
	}
	if p.AnthropicEffort != nil {
		s.cfg.Chat.AnthropicEffort = *p.AnthropicEffort
	}
	if p.Modalities != nil {
		s.cfg.Chat.Modalities = *p.Modalities
	}
	if p.EnableBash != nil {
		s.cfg.Tools.EnableBash = *p.EnableBash
	}
	if p.ToolShell != nil {
		s.cfg.Tools.Shell = *p.ToolShell
	}

	// 辅助模型：是否跟随主对话。
	//
	// 这里的顺序很重要：先确定 follow，再写独立字段，最后归一化。
	// 用户可能在同一个请求里既勾「跟随」又改了 fast 字段（界面不会，但 API 可能），
	// 那种情况下以「跟随」为准——他选的就是「不要再单独配」。
	if p.FastFollowChat != nil {
		s.cfg.Fast.FollowChat = *p.FastFollowChat
		if !*p.FastFollowChat {
			// 从跟随切到独立：把当前生效的 Chat 值拷过去当起点，
			// 否则界面会显示一堆空栏，用户不知道原来用的是哪个端点。
			s.cfg.Fast.Protocol = s.cfg.Chat.Protocol
			s.cfg.Fast.BaseURL = s.cfg.Chat.BaseURL
			s.cfg.Fast.APIKey = s.cfg.Chat.APIKey
			s.cfg.Fast.Model = s.cfg.Chat.Model
		}
	}
	if p.FastProtocol != nil && !s.cfg.Fast.FollowChat {
		proto := config.Protocol(strings.ToLower(*p.FastProtocol))
		if proto != config.ProtocolOpenAI && proto != config.ProtocolAnthropic {
			writeErr(w, 400, "fast_protocol 只能是 openai 或 anthropic")
			return
		}
		s.cfg.Fast.Protocol = proto
	}
	if p.FastBaseURL != nil && !s.cfg.Fast.FollowChat {
		s.cfg.Fast.BaseURL = strings.TrimRight(*p.FastBaseURL, "/")
	}
	if p.FastAPIKey != nil && *p.FastAPIKey != "" && !s.cfg.Fast.FollowChat {
		s.cfg.Fast.APIKey = *p.FastAPIKey
	}
	if p.ClearFastAPIKey != nil && *p.ClearFastAPIKey && !s.cfg.Fast.FollowChat {
		s.cfg.Fast.APIKey = ""
	}
	if p.FastModel != nil && !s.cfg.Fast.FollowChat {
		s.cfg.Fast.Model = *p.FastModel
	}
	if p.FastTemperature != nil && !s.cfg.Fast.FollowChat {
		s.cfg.Fast.Temperature = *p.FastTemperature
	}
	if p.FastMaxTokens != nil && !s.cfg.Fast.FollowChat {
		s.cfg.Fast.MaxTokens = *p.FastMaxTokens
	}
	// 推理旋钮与模态：就算“跟随主模型”，用户也可能只想给辅助模型换个轻量级别，
	// 所以这几个字段**不受 FollowChat 限制**，只要显式传了就写进去。
	// （未传就保持原值，不会被 Chat 覆盖：见 config.syncFast 的 keep 逻辑）
	if p.FastReasoningEffort != nil {
		s.cfg.Fast.ReasoningEffort = *p.FastReasoningEffort
	}
	if p.FastThinkingMode != nil {
		s.cfg.Fast.ThinkingMode = *p.FastThinkingMode
	}
	if p.FastThinkingBudget != nil {
		s.cfg.Fast.ThinkingBudget = *p.FastThinkingBudget
	}
	if p.FastAnthropicEffort != nil {
		s.cfg.Fast.AnthropicEffort = *p.FastAnthropicEffort
	}
	if p.FastModalities != nil {
		s.cfg.Fast.Modalities = *p.FastModalities
	}
	if p.ClearChatAPIKey != nil && *p.ClearChatAPIKey {
		s.cfg.Chat.APIKey = ""
	}

	// 记住改动前的 Chat，归一化后据此把「跟随型」的辅助端点推到新值。
	// 不这么做的话：用户切到 anthropic 保存，主对话走 /v1/messages，
	// 而内心评估与记忆编码还打在老 OpenAI 端点上——这就是「切了协议没用」。
	oldChat := s.cfg.Chat
	// 归一化：模态去重、推理强度合法化、重试次数夹紧、fast 跟随/独立归一。
	if err := config.Normalize(s.cfg); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// 只有「跟随 Chat」的辅助端点才跟着这次改动走；独立配置的原样保留。
	s.cfg.FollowChat(oldChat)

	// 重建客户端。
	//
	// agent.New 内部会 llm.New(Chat) 与 llm.New(Fast)，所以替换整个 agent 就等于
	// 让两个端点都换成新配置；旧 agent 上正在跑的那一轮会自然结束（它持有自己的客户端）。
	//
	// 旧 scheduler 必须先停掉：它的 loop 是非阻塞后台协程，不断开的话
	// 每次保存配置都会多一个一直跑到进程退出的协程，而且它们还引用着旧 agent。
	if s.scheduler != nil {
		s.scheduler.Stop()
	}
	s.agent = agent.New(s.cfg, s.db, s.mem, s.mind)
	s.agent.SetEmitter(s.hub.Emit)
	s.scheduler = agent.NewScheduler(s.cfg, s.agent, s.db, s.mem, s.mind)
	s.scheduler.Start()

	if err := SaveRuntime(s.cfg); err != nil {
		log.Printf("保存配置失败: %v", err)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// testConfig 测一下当前生效的端点能不能说话。
//
// 支持 ?target=fast 单独测辅助端点：用户分开配了两家供应商时，
// 「对话能通但内心评估 401」这种问题不测是发现不了的。
func (s *Server) testConfig(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	conf := s.cfg.Chat
	target := "chat"
	if r.URL.Query().Get("target") == "fast" {
		conf = s.cfg.Fast
		target = "fast"
	}
	client := llm.New(conf)
	resp, err := client.Stream(r.Context(), llm.Request{
		Messages:    []llm.Message{llm.TextMessage(llm.RoleUser, "请只回复两个字：在的")},
		Temperature: 0.1,
		MaxTokens:   32,
	}, nil)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "target": target, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":       true,
		"target":   target,
		"model":    conf.Model,
		"base_url": conf.BaseURL,
		"reply":    strings.TrimSpace(resp.Message.PlainText()),
		"usage":    resp.Usage,
		"elapsed":  time.Since(start).Round(time.Millisecond).String(),
	})
}

// listModels 向供应商拉取可用模型清单，供前端「选模型」用。
//
// 参数：
//   - target=chat|fast：用哪一套协议/地址/Key（不传就 chat）
//   - q：可选模糊过滤，前端也会再滤一遍，这里过滤是为了大列表时少传点数据
//
// 支持临时覆盖（protocol/base_url/api_key），这样用户刚改完地址还没保存
// 也能先点「拉模型」验证一下，而不是保存完才发现写错了。
func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	conf := s.cfg.Chat
	target := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("target")))
	if target == "fast" {
		conf = s.cfg.Fast
	}
	// GET 的临时覆盖（POST 也走这里，查询参数优先，便于 curl 调试）。
	if v := r.URL.Query().Get("protocol"); v != "" {
		conf.Protocol = config.Protocol(strings.ToLower(v))
	}
	if v := r.URL.Query().Get("base_url"); v != "" {
		conf.BaseURL = strings.TrimRight(v, "/")
	}
	// 不回传 Key：只用于本次请求。
	key := strings.TrimSpace(r.URL.Query().Get("api_key"))
	if key != "" {
		conf.APIKey = key
	}
	res := llm.ListModels(r.Context(), conf)
	if q := r.URL.Query().Get("q"); q != "" && len(res.Models) > 0 {
		res.Models = llm.FilterModels(res.Models, q)
	}
	writeJSON(w, 200, res)
}

// ---------- sessions ----------

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	list, err := s.db.ListSessions(r.Context(), 100)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if list == nil {
		list = []*store.Session{}
	}
	writeJSON(w, 200, list)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title string `json:"title"`
	}
	_ = readJSON(r, &body)
	sess, err := s.db.CreateSession(r.Context(), body.Title)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, sess)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sess, err := s.db.GetSession(r.Context(), id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if sess == nil {
		writeErr(w, 404, "会话不存在")
		return
	}
	msgs, err := s.db.Messages(r.Context(), id, 500)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if msgs == nil {
		msgs = []*store.Message{}
	}
	writeJSON(w, 200, map[string]any{"session": sess, "messages": msgs})
}

func (s *Server) patchSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title string `json:"title"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := s.db.RenameSession(r.Context(), r.PathValue("id"), body.Title); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	if err := s.db.DeleteSession(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- chat ----------

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID   string             `json:"session_id"`
		Message     string             `json:"message"`
		Attachments []store.Attachment `json:"attachments"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	body.Message = strings.TrimSpace(body.Message)
	// 带附件时可以只发文件不带文字（“帮我看下这个”这种省略）。
	if body.Message == "" && len(body.Attachments) == 0 {
		writeErr(w, 400, "消息为空")
		return
	}
	// 附件元数据只做基本清洗：路径必须是本服务 uploads 目录里的真实文件，
	// 否则模型拿着任意路径去读（比如 /etc/shadow）就成了越权读文件。
	atts, err := sanitizeAttachments(s.cfg.DataDir, body.Attachments)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	body.Attachments = atts
	if s.cfg.Chat.APIKey == "" {
		writeErr(w, 400, "还没有配置模型 API Key，请先在设置里填写")
		return
	}
	if body.SessionID == "" {
		sess, err := s.db.CreateSession(r.Context(), store.TrimTitle(body.Message))
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		body.SessionID = sess.ID
	} else {
		// 同步校验会话存在，否则异步执行时错误只能通过 WS 抛，
		// 客户端会看到一个 200 但永远没反应。
		sess, err := s.db.GetSession(r.Context(), body.SessionID)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if sess == nil {
			writeErr(w, 404, "会话不存在")
			return
		}
	}
	if s.agent == nil {
		writeErr(w, 500, "agent 未初始化")
		return
	}
	// 异步执行，结果通过 WebSocket 推送；HTTP 只负责受理。
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		err := s.agent.Turn(ctx, agent.TurnRequest{
			SessionID:   body.SessionID,
			Text:        body.Message,
			Attachments: body.Attachments,
		})
		if err != nil {
			s.hub.Emit(agent.Event{
				Type: "error",
				Data: mustJSON(map[string]string{"error": err.Error()}),
				At:   time.Now().UnixMilli(),
			})
		}
	}()
	writeJSON(w, 200, map[string]any{"ok": true, "session_id": body.SessionID})
}

// getLive 返回某会话「正在进行的一轮」的快照。
//
// 前端在挂载、刷新、切换会话、WS 重连这四个时机各拉一次：
// 只要 running=true，就能把思考过程 / 已生成的正文 / 工具轨迹一次性补回来，
// 之后继续接 WS 事件（turn 结束时收到 done 会自动清空）。
func (s *Server) getLive(w http.ResponseWriter, r *http.Request) {
	if s.agent == nil {
		writeJSON(w, 200, agent.LiveSnapshot{})
		return
	}
	writeJSON(w, 200, s.agent.Live(r.URL.Query().Get("session_id")))
}

// ---------- mind ----------

func (s *Server) getMind(w http.ResponseWriter, r *http.Request) {
	st, err := s.mind.Load(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"state":    st,
		"tier":     st.TrustTier(),
		"mood":     st.MoodLabel(),
		"tone":     st.Tone(),
		"name":     s.cfg.Mind.Name,
		"persona":  s.cfg.Mind.Persona,
		"baseline": mind.Baseline(st.Persona),
	})
}

func (s *Server) putMind(w http.ResponseWriter, r *http.Request) {
	var st mind.State
	if err := readJSON(r, &st); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := s.mind.Save(r.Context(), &st); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) mindHistory(w http.ResponseWriter, r *http.Request) {
	h, err := s.mind.History(r.Context(), 120)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if h == nil {
		h = []mind.Snapshot{}
	}
	writeJSON(w, 200, h)
}

// ---------- memories ----------

func (s *Server) listMemories(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	includeArchived := q.Get("archived") == "1"
	var kinds []memory.Kind
	if k := q.Get("kind"); k != "" {
		for _, part := range strings.Split(k, ",") {
			part = strings.TrimSpace(part)
			if memory.Kind(part).Valid() {
				kinds = append(kinds, memory.Kind(part))
			}
		}
	}
	list, total, err := s.mem.List(r.Context(), kinds, includeArchived, limit, offset)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if list == nil {
		list = []*memory.Memory{}
	}
	writeJSON(w, 200, map[string]any{"items": list, "total": total})
}

func (s *Server) createMemory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind       string  `json:"kind"`
		Content    string  `json:"content"`
		Importance float64 `json:"importance"`
		Pinned     bool    `json:"pinned"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if strings.TrimSpace(body.Content) == "" {
		writeErr(w, 400, "内容不能为空")
		return
	}
	kind := memory.Kind(body.Kind)
	if !kind.Valid() {
		kind = memory.KindSemantic
	}
	m, err := s.mem.Remember(r.Context(), memory.RememberInput{
		Kind: kind, Content: body.Content, Importance: body.Importance,
		Pinned: body.Pinned, Subject: "user", Source: "manual",
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) updateMemory(w http.ResponseWriter, r *http.Request) {
	m, err := s.mem.Get(r.Context(), r.PathValue("id"))
	if err != nil || m == nil {
		writeErr(w, 404, "记忆不存在")
		return
	}
	var body struct {
		Content    *string  `json:"content"`
		Importance *float64 `json:"importance"`
		Pinned     *bool    `json:"pinned"`
		Archived   *bool    `json:"archived"`
		Kind       *string  `json:"kind"`
	}
	if err := readJSON(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if body.Content != nil {
		m.Content = *body.Content
	}
	if body.Importance != nil {
		m.Importance = *body.Importance
	}
	if body.Pinned != nil {
		m.Pinned = *body.Pinned
	}
	if body.Archived != nil {
		m.Archived = *body.Archived
	}
	if body.Kind != nil && memory.Kind(*body.Kind).Valid() {
		m.Kind = memory.Kind(*body.Kind)
	}
	if err := s.mem.Update(r.Context(), m); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) deleteMemory(w http.ResponseWriter, r *http.Request) {
	if err := s.mem.Delete(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) searchMemories(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	k, _ := strconv.Atoi(r.URL.Query().Get("k"))
	if k <= 0 {
		k = 12
	}
	query := memory.Query{Text: q, K: k, RequireMatch: true}
	if kind := memory.Kind(r.URL.Query().Get("kind")); kind.Valid() {
		query.Kinds = []memory.Kind{kind}
	}
	list, err := s.mem.Retrieve(r.Context(), query)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if list == nil {
		list = []*memory.Memory{}
	}
	writeJSON(w, 200, list)
}

func (s *Server) memoryStats(w http.ResponseWriter, r *http.Request) {
	st, err := s.mem.Stats(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

func (s *Server) memoryDecay(w http.ResponseWriter, r *http.Request) {
	rep, err := s.mem.Decay(r.Context(), 60)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 兜底：nil 切片会被序列化成 null，前端会崩。
	if rep == nil {
		rep = &memory.DecayReport{Points: []memory.DecayPoint{}}
	}
	if rep.Points == nil {
		rep.Points = []memory.DecayPoint{}
	}
	writeJSON(w, 200, rep)
}

func (s *Server) memoryGraph(w http.ResponseWriter, r *http.Request) {
	g, err := s.mem.GraphData(r.Context(), 100)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if g.Nodes == nil {
		g.Nodes = []memory.GraphNode{}
	}
	if g.Edges == nil {
		g.Edges = []memory.GraphEdge{}
	}
	writeJSON(w, 200, g)
}

func (s *Server) exportMemories(w http.ResponseWriter, r *http.Request) {
	items, err := s.mem.Export(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="jarvis-memories.json"`)
	writeJSON(w, 200, items)
}

func (s *Server) importMemories(w http.ResponseWriter, r *http.Request) {
	var items []map[string]any
	if err := readJSON(r, &items); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	n, err := s.mem.Import(r.Context(), items)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"imported": n})
}

func (s *Server) consolidate(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	st, err := s.mind.Load(ctx)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	res, err := s.mem.Consolidate(ctx, llm.New(s.cfg.Fast),
		st.PersonaText(), st.Describe(s.cfg.Mind.Name))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) triggerProactive(w http.ResponseWriter, r *http.Request) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_ = s.scheduler.TriggerNow(ctx)
	}()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---------- 静态资源 ----------

// spaGuard 把 /api/ 与 /ws 的未匹配请求挡回去，返回 JSON 404，
// 而不是让它们在 SPA 里变成 200 + HTML。
func spaGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/") || p == "/api" || strings.HasPrefix(p, "/ws") {
			writeErr(w, http.StatusNotFound,
				fmt.Sprintf("%s %s 不存在（可用路径请见 /api/health）", r.Method, p))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) staticHandler() http.Handler {
	// 优先使用磁盘目录（开发模式），否则用内嵌的 dist。
	if s.cfg.Server.StaticDir != "" {
		if st, err := os.Stat(filepath.Join(s.cfg.Server.StaticDir, "index.html")); err == nil && !st.IsDir() {
			return spaFileServer(s.cfg.Server.StaticDir)
		}
	}
	if s.assets != nil {
		if _, err := fs.Stat(s.assets, "index.html"); err == nil {
			return spaFS(s.assets)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(placeholderHTML))
	})
}

// setStaticCacheHeaders 给静态资源打缓存策略。
//
// 规则取决于文件名里有没有内容 hash：
//
//   - /assets/index-CMe-jFIX.js 这类带 hash 的：**可以永久缓存**。
//     内容变了文件名就变，不存在「拿到旧版本」的可能。
//   - index.html 与其它不带 hash 的（favicon 等）：**必须每次回源**。
//     它是入口，里面写着当前该加载哪个 hash 的资源名；一旦被浏览器按
//     启发式缓存住，就会一直引用已经删掉的旧 assets，表现为「部署了新版本
//     但界面还是老样子」——这次就踩到了。用 no-cache（而非 no-store）
//     是因为允许 304，省流量但保证正确性。
func setStaticCacheHeaders(h http.Header, name string) {
	if strings.HasPrefix(name, "assets/") && hasContentHash(name) {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
		return
	}
	h.Set("Cache-Control", "no-cache, must-revalidate")
}

// hasContentHash 判断文件名是否带 vite 风格的内容 hash（如 index-CMe-jFIX.js）。
//
// 坑：vite 的 hash 里**自己也可能含 "-"**（index-CMe-jFIX 的 hash 是 "CMe-jFIX"），
// 所以不能取「最后一个 -」之后的部分（那样只剩 jFIX，4 位）。
// 正确做法：从第一个 "-" 开始往后看，只要该段长度 >= 8 就认为带 hash。
//
// 判断必须偏保守——认不出就退回 no-cache（只损失一点缓存），
// 绝不能把 index.html 误判成可缓存（那会让用户长期看到旧页面）。
func hasContentHash(name string) bool {
	base := name
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	dot := strings.IndexByte(base, '.')
	if dot < 0 {
		return false
	}
	stem := base[:dot]
	i := strings.IndexByte(stem, '-')
	if i < 0 || len(stem)-i-1 < 8 {
		return false
	}
	for _, c := range stem[i+1:] {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// shouldSPAFallback 判断一个未命中的路径该不该回退到 index.html。
//
// SPA 回退只应作用于**前端路由**（/chat、/memory 这类）。对静态资源
// （带扩展名的，如 /assets/index-OLD.css）必须返回 404——
// 否则浏览器会拿到一份 HTML 却当 CSS/JS 解析，表现是**样式整体消失**：
// 页面结构还在，但排版全无，看起来就像某个区域被压成一条线。
//
// 这个 bug 实际发生过：部署新版本后浏览器仍拿着旧 index.html，
// 去请求已经删掉的旧 CSS，服务端回 200 + HTML，页面样式全丢。
// 正确的行为是回 404，让浏览器知道"这个资源不存在"，配合
// no-cache 的 index.html 就能自然恢复。
func shouldSPAFallback(p string) bool {
	// 有扩展名的当作静态资源（.html 本身除外，它就该 200/404 由 FS 决定）
	ext := path.Ext(p)
	if ext == "" || ext == ".html" {
		return true
	}
	return false
}

func spaFS(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(fsys, p); err != nil {
			if !shouldSPAFallback(p) {
				// 静态资源缺失：明确 404，不要拿 HTML 冒充
				http.NotFound(w, r)
				return
			}
			// 前端路由：回退到 index.html
			p = "index.html"
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		setStaticCacheHeaders(w.Header(), p)
		fileServer.ServeHTTP(w, r)
	})
}

func spaFileServer(dir string) http.Handler {
	fileServer := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := filepath.Join(dir, filepath.Clean("/"+r.URL.Path))
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			if !shouldSPAFallback(strings.TrimPrefix(r.URL.Path, "/")) {
				// 同 spaFS：静态资源缺失就 404，别拿 HTML 冒充 CSS/JS
				http.NotFound(w, r)
				return
			}
			setStaticCacheHeaders(w.Header(), "index.html")
			http.ServeFile(w, r, filepath.Join(dir, "index.html"))
			return
		}
		rel, _ := filepath.Rel(dir, p)
		setStaticCacheHeaders(w.Header(), filepath.ToSlash(rel))
		fileServer.ServeHTTP(w, r)
	})
}

// reasoningLevels 把配置层的枚举表转成前端好用的形式（保留给旧版本前端）。
func reasoningLevels() []map[string]string {
	out := make([]map[string]string, 0, len(config.ReasoningLevels))
	for _, l := range config.ReasoningLevels {
		out = append(out, map[string]string{"value": l.Value, "label": l.Label})
	}
	return out
}

// maskKey 只暴露末尾 4 位。
//
// 不能保留前缀：形如 sk-ant-、sk-proj- 的 Key 前几位就带着厂商与用途信息，
// 截图进 README、日志被贴到 issue 里的时候，前缀足够拼出“这个人在用哪家的什么 Key”。
// 尾巴 4 位只用于让用户确认“换没换”，泄漏了也无法复原完整凭据。
func maskKey(k string) string {
	if k == "" {
		return ""
	}
	r := []rune(k)
	if len(r) <= 4 {
		return strings.Repeat("•", len(r))
	}
	return strings.Repeat("•", 8) + string(r[len(r)-4:])
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

var placeholderHTML = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><title>贾维斯</title>
<style>
body{margin:0;height:100vh;display:flex;align-items:center;justify-content:center;
background:#0a0c12;color:#cfd6e6;font-family:system-ui,-apple-system,"PingFang SC",sans-serif}
.box{text-align:center;line-height:1.9}
code{background:#151a26;padding:2px 8px;border-radius:5px;color:#7fd1ff}
</style></head>
<body><div class="box">
<h2 style="font-weight:500;letter-spacing:2px">贾维斯 · 前端未构建</h2>
<p>执行 <code>cd web && npm install && npm run build</code> 后重启，<br>或用 <code>make dev</code> 启动开发服务器。</p>
</div></body></html>`

var errNotConfigured = errors.New("not configured")

var _ = fmt.Sprintf
