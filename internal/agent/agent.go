package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/memory"
	"github.com/jarvis-agent/jarvis/internal/mind"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// Event 是认知循环对外播报的一切。
// 前端据此渲染"内心活动"面板，这是产品体验的核心差异点。
type Event struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
	At   int64           `json:"at"`
}

type ThinkEvent struct {
	Stage string `json:"stage"` // appraisal / recall / plan / reflect / consolidate
	Text  string `json:"text"`
}

type TokenEvent struct {
	Text string `json:"text"`
}

type ToolEvent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Args   string `json:"args"`
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
	Done   bool   `json:"done"`
}

type RecallEvent struct {
	Memory *memory.Memory `json:"memory"`
}

type StateEvent struct {
	State *mind.State `json:"state"`
}

type DoneEvent struct {
	MessageID string    `json:"message_id"`
	Content   string    `json:"content"`
	Usage     llm.Usage `json:"usage"`
	// Thought 是本回合的内心独白快照。前端拿它渲染可折叠的推理块，
	// 否则刚生成的这条消息要等刷页之后才看得到思考过程。
	Thought string `json:"thought"`
	// Tools 是本回合的工具调用轨迹，一起回给前端即时渲染。
	Tools     []ToolEvent `json:"tools,omitempty"`
	Proactive bool        `json:"proactive"`
}

// Agent 是贾维斯的运行时。
type Agent struct {
	cfg   *config.Config
	chat  llm.Client
	fast  llm.Client
	mem   *memory.Engine
	mind  *mind.Repo
	db    *store.DB
	tools []ToolImpl

	mu     sync.Mutex
	turnNo int64
	// inner 记录当前回合累积的内心独白（think 阶段）。
	inner []string
	// compacting 记录各会话上次滚动摘要的时间，用于节流。
	compacting map[string]int64
	lastActive int64
	emit       func(Event)
	busy       atomic.Bool
}

func New(cfg *config.Config, db *store.DB, mem *memory.Engine, mindRepo *mind.Repo) *Agent {
	a := &Agent{
		cfg:  cfg,
		chat: llm.New(cfg.Chat),
		fast: llm.New(cfg.Fast),
		mem:  mem,
		mind: mindRepo,
		db:   db,
	}
	a.tools = BuildTools(ToolDeps{Mem: mem, DB: db})
	return a
}

// SetEmitter 注册事件广播（由 server 注入 WS 广播）。
func (a *Agent) SetEmitter(fn func(Event)) { a.emit = fn }

func (a *Agent) send(t string, data any) {
	if a.emit == nil {
		return
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	a.emit(Event{Type: t, Data: raw, At: time.Now().UnixMilli()})
}

// recordInner 只记录到本回合的独白缓冲，不广播。
// 流式推理已经逐字发过 WS 事件，不能再发一次。
func (a *Agent) recordInner(stage, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	a.mu.Lock()
	a.inner = append(a.inner, "["+stage+"] "+text)
	a.mu.Unlock()
}

func (a *Agent) think(stage, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	// 内心独白同时进入本回合的 Thought 记录，
	// 这样历史回看时能看到"当时在想什么"，而不只是最终回复。
	//
	// 关键：独白和模型原生推理用**同一条缓冲**，按发生顺序追加。
	// 之前推理单独存一个数组、落库时拼在最前面，导致「体会 / 回想」被排到了推理后面，
	// 时间线是倒的。
	a.recordInner(stage, text)
	a.send("think", ThinkEvent{Stage: stage, Text: text})
}

// resetInner 在每轮开始时清空内心独白缓冲。
func (a *Agent) resetInner() {
	a.mu.Lock()
	a.inner = nil
	a.mu.Unlock()
}

// takeInner 取出本回合累积的内心独白。
func (a *Agent) takeInner() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]string, len(a.inner))
	copy(out, a.inner)
	a.inner = nil
	return out
}

// TurnRequest 是一次用户输入的上下文。
type TurnRequest struct {
	SessionID string
	Text      string
	Proactive bool
	// Hint 用于主动开口时给出线索（如未完成的 goal）。
	Hint string
}

// Turn 执行完整的认知循环。
//
// 流程：
//  1. 状态回归（情绪随时间衰减到基线）
//  2. 认知评估（System 1）：情绪增量、关系调整、内心独白
//  3. 记忆检索（混合检索 + 图扩散）
//  4. 主推理（System 2）：流式 + 工具循环
//  5. 记忆写入 + 状态持久化
//  6. 后台反思/巩固（不阻塞用户）
func (a *Agent) Turn(ctx context.Context, req TurnRequest) error {
	if !a.busy.CompareAndSwap(false, true) {
		return errors.New("上一轮还在进行中")
	}
	defer a.busy.Store(false)

	start := time.Now()
	a.resetInner()
	session, err := a.db.GetSession(ctx, req.SessionID)
	if err != nil {
		return err
	}
	if session == nil {
		return fmt.Errorf("会话不存在")
	}

	state, err := a.mind.Load(ctx)
	if err != nil {
		return err
	}
	state.DecayMood(start.Unix())

	// ---------- 持久化用户消息 ----------
	userMsg := &store.Message{
		SessionID: req.SessionID,
		Role:      "user",
		Content:   req.Text,
	}
	if req.Proactive {
		userMsg.Role = "system"
		userMsg.Content = "（触发：主动开口。" + req.Hint + "）"
	}
	if err := a.db.AppendMessage(ctx, userMsg); err != nil {
		return err
	}
	a.lastActive = start.Unix()
	a.send("user", map[string]any{"id": userMsg.ID, "content": userMsg.Content, "seq": userMsg.Seq, "proactive": req.Proactive})

	// ---------- ① 认知评估 ----------
	var appraisal *mind.Appraisal
	if !req.Proactive {
		recent, _ := a.recentTranscript(ctx, req.SessionID, 8)
		a.think("appraisal", "正在体会这句话背后的东西…")
		ap, err := mind.Appraise(ctx, a.fast, a.cfg.Mind.Name,
			state.PersonaText(), state.Describe(a.cfg.Mind.Name), recent, req.Text)
		if err != nil {
			ap = mind.HeuristicAppraisal(req.Text)
		}
		appraisal = ap
		state.ApplyDelta(ap.EmotionDelta, ap.Salience)
		state.UpdateRelationship(ap.SelfDisclosure, ap.EmotionalDepth, ap.Appreciation, ap.Conflict, ap.Engaged)
		drift := mind.BigFive{
			Openness:          ap.PersonaDrift.Openness,
			Conscientiousness: ap.PersonaDrift.Conscientiousness,
			Extraversion:      ap.PersonaDrift.Extraversion,
			Agreeableness:     ap.PersonaDrift.Agreeableness,
			Neuroticism:       ap.PersonaDrift.Neuroticism,
		}
		state.Drift(drift, 0.003*ap.Salience)

		if ap.Interpretation != "" {
			a.think("appraisal", ap.Interpretation)
		}
		if d := describeDelta(ap.EmotionDelta); d != "" {
			a.think("emotion", d)
		}
		a.send("appraisal", ap)
	} else {
		state.UpdateRelationship(0, 0, 0, 0, false)
	}
	state.Turns++
	a.send("state", StateEvent{State: state})

	// ---------- ② 记忆检索 ----------
	a.think("recall", "回想与之相关的事…")
	queryText := req.Text
	if req.Proactive {
		queryText = req.Hint + " " + a.recentUserText(ctx, req.SessionID, 3)
	}
	if appraisal != nil && appraisal.Interpretation != "" {
		queryText += " " + appraisal.Interpretation
	}
	mems, err := a.mem.Retrieve(ctx, memory.Query{
		Text:       queryText,
		K:          a.cfg.Memory.MaxCoreMemories,
		Touch:      true,
		BoostKinds: []memory.Kind{memory.KindGoal, memory.KindIdentity, memory.KindSemantic},
	})
	if err != nil {
		mems = nil
	}
	if len(mems) > 0 {
		for _, m := range mems {
			a.send("recall", RecallEvent{Memory: m})
		}
		a.think("recall", fmt.Sprintf("想起了 %d 件事，最清晰的是：%s", len(mems), truncate(mems[0].Content, 60)))
	} else {
		// 即使为空也发一次事件，让前端能明确显示"这次没想起什么"，
		// 而不是一片沉默让人以为系统卡住。
		a.send("recall", RecallEvent{Memory: nil})
		a.think("recall", "没有特别相关的记忆，先从眼前这句开始。")
	}

	// ---------- ③ 主推理 ----------
	systemPrompt := BuildSystemPrompt(Context{
		Name:          a.cfg.Mind.Name,
		Persona:       a.cfg.Mind.Persona,
		State:         state,
		Memories:      mems,
		Summary:       session.Summary,
		Now:           start,
		ToolNames:     toolNames(a.tools),
		Proactive:     req.Proactive,
		ProactiveHint: req.Hint,
		MoodNote: func() string {
			if appraisal != nil {
				return appraisal.Interpretation
			}
			return ""
		}(),
		EvidenceMode: true,
	})

	history, err := a.db.Messages(ctx, req.SessionID, 40)
	if err != nil {
		return err
	}
	llmMsgs := buildHistory(history, a.cfg.Mind.Name)

	content, usage, toolLog, err := a.generate(ctx, systemPrompt, llmMsgs)
	if err != nil {
		// 把错误也变成贾维斯的一句话，而不是抛白屏。
		content = errorLine(err)
		a.think("error", "生成失败："+err.Error())
	}

	// ---------- ④ 写入助手消息 ----------
	// 收尾独白必须在落库前生成，保证「刷新后还能看到」与实时界面一致。
	a.think("done", fmt.Sprintf("（这一轮用了 %s）", humanDuration(time.Since(start))))
	// 内心独白与原生推理在同一条缓冲里按时间排序，takeInner 直接给出最终结果。
	thoughts := a.takeInner()
	moodSnap, _ := json.Marshal(state)
	var toolsSnap json.RawMessage
	if len(toolLog) > 0 {
		toolsSnap, _ = json.Marshal(toolLog)
	}
	reply := &store.Message{
		SessionID: req.SessionID,
		Role:      "assistant",
		Content:   content,
		Thought:   strings.Join(thoughts, "\n"),
		Tools:     toolsSnap,
		Mood:      moodSnap,
		TokensIn:  usage.PromptTokens,
		TokensOut: usage.CompletionTokens,
		Proactive: req.Proactive,
	}
	if err := a.db.AppendMessage(ctx, reply); err != nil {
		return err
	}
	a.send("done", DoneEvent{
		MessageID: reply.ID,
		Content:   content,
		Usage:     usage,
		Thought:   reply.Thought,
		Tools:     toolLog,
		Proactive: reply.Proactive,
	})

	// 首条消息自动命名会话。主动开口的内容不能当标题（那是它说的话，不是用户的话题）。
	if !req.Proactive && (session.MessageCount == 0 || session.Title == "新的对话" || session.Title == "初次见面") {
		_ = a.db.RenameSession(ctx, session.ID, store.TrimTitle(req.Text))
	}

	// ---------- ⑤ 记忆编码 + 状态保存 ----------
	a.mu.Lock()
	a.turnNo++
	turn := a.turnNo
	a.mu.Unlock()
	_ = a.mind.Save(ctx, state)

	// postTurn 里的内心活动属于后台任务，前端在 done 之后会忽略，
	// 不会重新拉起「思考中」状态。
	go a.postTurn(context.WithoutCancel(ctx), session.ID, req.Text, content,
		appraisal, turn, a.cfg.Memory.ConsolidateEvery)

	return nil
}

// generate 执行带工具循环的流式生成。
func (a *Agent) generate(ctx context.Context, system string, msgs []llm.Message) (string, llm.Usage, []ToolEvent, error) {
	var (
		usage   llm.Usage
		toolLog []ToolEvent
		answer  strings.Builder
	)
	toolDefs := make([]llm.Tool, 0, len(a.tools))
	toolMap := map[string]ToolImpl{}
	for _, t := range a.tools {
		toolDefs = append(toolDefs, t.Def)
		toolMap[t.Def.Name] = t
	}

	const maxRounds = 6
	// preamble 收集工具调用轮回里的"前言"（模型说要做什么），
	// 若最终轮模型什么都没说，就用它兜底，避免用户只看到一片空白。
	var preamble []string
	for round := 0; round < maxRounds; round++ {
		var roundText strings.Builder
		// 推理增量必须整段累积。streaming 的 Thinking 是**字符级碎片**，
		// 逐条 append 再按行 join，会把一段连续思考拆成几十行碎词（实测平均每行 8 字）。
		// 实时界面看的是拼接后的流，所以只有刷新后才暴露这个 bug。
		var roundReasoning strings.Builder
		resp, err := a.chat.Stream(llm.Request{
			System:      system,
			Messages:    msgs,
			Tools:       toolDefs,
			Temperature: a.cfg.Chat.Temperature,
			MaxTokens:   a.cfg.Chat.MaxTokens,
		}, func(c llm.Chunk) error {
			if c.Thinking != "" {
				roundReasoning.WriteString(c.Thinking)
				a.send("reasoning", TokenEvent{Text: c.Thinking})
			}
			if c.Text != "" {
				roundText.WriteString(c.Text)
				answer.WriteString(c.Text)
				a.send("token", TokenEvent{Text: c.Text})
			}
			if c.ToolStart != nil {
				a.send("tool", ToolEvent{ID: c.ToolStart.ID, Name: c.ToolStart.Name})
			}
			return nil
		})
		// 一轮推理整段入账，保留模型原生的换行（那是它自己的分段，不是我们加的）。
		// 写进同一条独白缓冲，位置就是它真实出现的时刻（工具调用之前的推理在调用之前）。
		// trim 之后再把 token 边界造成的断行粘回句子，
		// 否则库里存的是「fetch / , memory_stats / 。」这种竖排碎片。
		if s := store.JoinThoughtFragments(strings.TrimSpace(roundReasoning.String())); s != "" {
			a.recordInner("reasoning", s)
		}
		if err != nil {
			return answer.String(), usage, toolLog, err
		}
		usage.PromptTokens += resp.Usage.PromptTokens
		usage.CompletionTokens += resp.Usage.CompletionTokens

		if !resp.Message.HasToolUse() {
			break
		}
		if s := strings.TrimSpace(roundText.String()); s != "" {
			preamble = append(preamble, s)
		}
		// 工具轮：模型说的话如果只是「我要调用工具」的前言，不作为最终答案。
		msgs = append(msgs, resp.Message)
		for _, tu := range resp.Message.ToolUses() {
			impl, ok := toolMap[tu.ToolName]
			if !ok {
				msgs = append(msgs, toolResultMsg(tu.ToolUseID, "工具不存在: "+tu.ToolName, true))
				continue
			}
			a.think("tool", "调用 "+tu.ToolName+"…")
			a.send("tool", ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input)})
			tctx, cancel := context.WithTimeout(ctx, 40*time.Second)
			out, err := impl.Run(tctx, tu.Input)
			cancel()
			if err != nil {
				out = "工具执行失败: " + err.Error()
				msgs = append(msgs, toolResultMsg(tu.ToolUseID, out, true))
				ev := ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input), Error: err.Error(), Done: true}
				toolLog = append(toolLog, ev)
				a.send("tool", ev)
			} else {
				msgs = append(msgs, toolResultMsg(tu.ToolUseID, out, false))
				ev := ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input), Result: truncate(out, 1200), Done: true}
				toolLog = append(toolLog, ev)
				a.send("tool", ev)
			}
		}
		if round == maxRounds-1 {
			// 强制收束：不再提供工具
			toolDefs = nil
		}
	}
	final := strings.TrimSpace(answer.String())
	if final == "" && len(preamble) > 0 {
		final = preamble[len(preamble)-1]
	}
	return final, usage, toolLog, nil
}

func toolResultMsg(id, content string, isErr bool) llm.Message {
	return llm.Message{
		Role: llm.RoleTool,
		Blocks: []llm.Block{{
			Type: llm.BlockToolResult, ResultFor: id, Text: content, IsError: isErr,
		}},
	}
}

func buildHistory(msgs []*store.Message, name string) []llm.Message {
	out := make([]llm.Message, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case "user":
			out = append(out, llm.TextMessage(llm.RoleUser, m.Content))
		case "assistant":
			// 主动开口的助手消息在历史里保留，但用括号标注，避免模型误以为用户在说话。
			text := m.Content
			if m.Proactive {
				text = "（我主动说的）" + text
			}
			out = append(out, llm.TextMessage(llm.RoleAssistant, text))
		case "system":
			// 系统触发标记作为 user 侧的元信息
			out = append(out, llm.TextMessage(llm.RoleUser, "["+m.Content+"]"))
		}
	}
	// 合并相邻同角色，部分上游（Anthropic）要求严格交替。
	merged := make([]llm.Message, 0, len(out))
	for _, m := range out {
		if n := len(merged); n > 0 && merged[n-1].Role == m.Role {
			merged[n-1] = llm.TextMessage(m.Role, merged[n-1].PlainText()+"\n"+m.PlainText())
			continue
		}
		merged = append(merged, m)
	}
	// 末尾必须是 user
	if n := len(merged); n > 0 && merged[n-1].Role == llm.RoleAssistant {
		// 主动开口时确实可能末尾是 assistant，这是允许的。
	}
	return merged
}

// postTurn 是后台任务：记忆编码、反思、巩固、遗忘。
func (a *Agent) postTurn(ctx context.Context, sessionID, userText, reply string, ap *mind.Appraisal, turn int64, consolidateEvery int) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	// 记忆编码
	transcript := "用户：" + userText + "\n" + a.cfg.Mind.Name + "：" + reply
	if ap != nil && ap.Interpretation != "" {
		transcript += "\n（当时的内部解读：" + ap.Interpretation + "）"
	}
	res, err := a.mem.EncodeWithModel(ctx, a.fast, transcript, memory.TurnMeta{
		SessionID: sessionID, Source: "turn",
	})
	if err != nil {
		// 模型失败时用规则兜底：至少把用户自述的事实记为情景记忆。
		if ap != nil && (ap.ShouldRemember || ap.SelfDisclosure > 0.35) {
			_, _ = a.mem.Remember(ctx, memory.RememberInput{
				Kind:       memory.KindEpisodic,
				Content:    "用户说：" + truncate(userText, 400),
				Importance: clamp01(0.35 + 0.4*ap.Salience),
				Emotional:  clamp01(ap.EmotionalDepth),
				Subject:    "user",
				Source:     "fallback",
				SessionID:  sessionID,
			})
		}
	} else if len(res.Memories) > 0 || len(res.Edges) > 0 {
		saved, _ := a.mem.Persist(ctx, res, memory.TurnMeta{SessionID: sessionID, Source: "turn"})
		if len(saved) > 0 {
			a.think("memory", fmt.Sprintf("记住了 %d 件事。", len(saved)))
		}
	}

	// 定期巩固
	if consolidateEvery > 0 && turn%int64(consolidateEvery) == 0 {
		a.think("consolidate", "整理最近的记忆，把它们连起来…")
		st, err := a.mind.Load(ctx)
		if err == nil {
			summary, _ := a.mem.Consolidate(ctx, a.fast, st.PersonaText(), st.Describe(a.cfg.Mind.Name))
			if summary != nil && summary.Summary != "" {
				a.think("consolidate", summary.Summary)
				// 注意：这里**不**写 session.Summary。巩固产出的是「关于这个人的洞察」，
				// 而 session.Summary 是「这段对话的滚动摘要」，两者用途不同。
				// 把洞察当对话上下文喂给主模型会让它误以为那是刚才说的话。
				// 巩固结果已作为 reflection 记忆入库，会通过检索自然回到上下文。
			}
		}
		n, _ := a.mem.Forget(ctx)
		if n > 0 {
			a.think("consolidate", fmt.Sprintf("淡化了 %d 条不再重要的记忆。", n))
		}
	}
}

func (a *Agent) recentTranscript(ctx context.Context, sessionID string, n int) (string, error) {
	msgs, err := a.db.Messages(ctx, sessionID, n)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, m := range msgs {
		if m.Role == "assistant" {
			sb.WriteString(a.cfg.Mind.Name + "：" + truncate(m.Content, 300) + "\n")
		} else if m.Role == "user" {
			sb.WriteString("用户：" + truncate(m.Content, 300) + "\n")
		}
	}
	return sb.String(), nil
}

func (a *Agent) recentUserText(ctx context.Context, sessionID string, n int) string {
	msgs, err := a.db.Messages(ctx, sessionID, n*3)
	if err != nil {
		return ""
	}
	var parts []string
	for _, m := range msgs {
		if m.Role == "user" {
			parts = append(parts, truncate(m.Content, 200))
		}
	}
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	return strings.Join(parts, " / ")
}

func toolNames(tools []ToolImpl) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Def.Name)
	}
	sort.Strings(out)
	return out
}

func describeDelta(d mind.PAD) string {
	var parts []string
	if d.Valence > 0.15 {
		parts = append(parts, "心情往上走了")
	} else if d.Valence < -0.15 {
		parts = append(parts, "心里沉了一下")
	}
	if d.Arousal > 0.2 {
		parts = append(parts, "精神提了起来")
	} else if d.Arousal < -0.2 {
		parts = append(parts, "放松下来")
	}
	if d.Dominance > 0.2 {
		parts = append(parts, "对局面更有把握")
	} else if d.Dominance < -0.2 {
		parts = append(parts, "有些拿不准")
	}
	return strings.Join(parts, "，")
}

func truncate(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func errorLine(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "401") || strings.Contains(msg, "403"):
		return "我这边连不上模型服务——看起来 API Key 没有通过验证。你可以在设置里检查一下。"
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline"):
		return "刚才那边响应太慢了，我等到超时。要不要再试一次？"
	case strings.Contains(msg, "connect") || strings.Contains(msg, "dial"):
		return "我连不上模型服务，网络或地址可能有问题。"
	default:
		return "出了点问题：" + truncate(msg, 160)
	}
}

// compactSession 把长会话滚动压缩成一段摘要。
//
// 触发条件：会话消息数超过阈值。每次只压缩「摘要时间点之前」的消息，
// 并把它接在已有摘要后面，因此摘要长度是 O(1) 的，而记忆覆盖范围是 O(n) 的。
// 这对应 MemGPT 的 recursive summarization，是长对话能一直聊下去的关键。
//
// 节流：同一会话两次压缩之间至少间隔 10 分钟，避免每轮都跑一次小模型。
func (a *Agent) compactSession(ctx context.Context, sessionID string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	a.mu.Lock()
	if a.compacting == nil {
		a.compacting = map[string]int64{}
	}
	last := a.compacting[sessionID]
	if time.Now().Unix()-last < 600 {
		a.mu.Unlock()
		return
	}
	a.compacting[sessionID] = time.Now().Unix()
	a.mu.Unlock()

	session, err := a.db.GetSession(ctx, sessionID)
	if err != nil || session == nil {
		return
	}

	// 取较早的一段（不包含最近 12 条，保证近处上下文完整）。
	all, err := a.db.Messages(ctx, sessionID, 400)
	if err != nil || len(all) < 20 {
		return
	}
	cut := len(all) - 12
	if cut <= 0 {
		return
	}
	older := all[:cut]

	var sb strings.Builder
	for _, m := range older {
		switch m.Role {
		case "user":
			sb.WriteString("用户：" + truncate(m.Content, 300) + "\n")
		case "assistant":
			sb.WriteString(a.cfg.Mind.Name + "：" + truncate(m.Content, 300) + "\n")
		}
	}
	transcript := sb.String()
	if rs := []rune(transcript); len(rs) > 12000 {
		transcript = string(rs[len(rs)-12000:])
	}

	summary, err := SummarizeConversation(ctx, a.fast, session.Summary, transcript)
	if err != nil || strings.TrimSpace(summary) == "" {
		return
	}
	if err := a.db.SetSessionSummary(ctx, sessionID, summary); err != nil {
		return
	}
	a.think("memory", "把这段长对话收成了一小段梗概。")
}
