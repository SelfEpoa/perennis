package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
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
	// Session 是事件所属会话。以前没有这个字段，前端只能"收到就渲染"，
	// 于是切换会话或同时开多个标签页时，A 会话的流式输出会跑到 B 会话里。
	Session string `json:"session,omitempty"`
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

// LiveSnapshot 是「正在进行的这一轮」的实时快照。
//
// 为什么需要它：实时内容以前只存在于 WS 事件里，前端一旦刷新或切会话，
// 这些事件就永远丢了——界面回到空闲，后端还在跑，用户以为它停了。
// 服务端在内存里保留一份快照，重连 / 切回来时一次性取回，接上后续事件即可继续渲染。
type LiveSnapshot struct {
	SessionID string           `json:"session_id"`
	Running   bool             `json:"running"`
	StartedAt int64            `json:"started_at"`
	Thoughts  []ThinkEvent     `json:"thoughts"`
	Recalled  []*memory.Memory `json:"recalled"`
	Tools     []ToolEvent      `json:"tools"`
	Draft     string           `json:"draft"`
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
	Tools []ToolEvent `json:"tools,omitempty"`
	// Shares 是本回合主动分享给用户的资源（图片/网页/文件/音频/视频）。
	Shares    []store.Share `json:"shares,omitempty"`
	Proactive bool          `json:"proactive"`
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

	// liveMu 保护 live 与 currentSession。
	// live 是「当前正在进行的一轮」的快照，供重连 / 切会话时恢复界面。
	liveMu         sync.Mutex
	live           *LiveSnapshot
	currentSession string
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
	a.tools = BuildTools(ToolDeps{
		Mem: mem, DB: db,
		// 主动分享的本地文件要落到浏览器可访问的目录，否则前端拿到的是服务器路径。
		UploadsDir: filepath.Join(cfg.DataDir, "uploads"),
		DataDir:    cfg.DataDir,
	}, cfg.Tools, cfg.Chat.Modalities)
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
	a.liveMu.Lock()
	sess := a.currentSession
	a.liveMu.Unlock()
	a.emit(Event{Type: t, Data: raw, At: time.Now().UnixMilli(), Session: sess})
}

// ---------- 进行中快照 ----------

// beginLive 在一轮开始时创建快照。
// 之后每个事件都同时写进快照，于是刷新/断线重连能拿回「进行到哪了」。
func (a *Agent) beginLive(sessionID string) {
	a.liveMu.Lock()
	a.currentSession = sessionID
	a.live = &LiveSnapshot{SessionID: sessionID, Running: true, StartedAt: time.Now().UnixMilli()}
	a.liveMu.Unlock()
}

// endLive 本轮结束，清掉快照（但保留 currentSession 供后续事件归属）。
func (a *Agent) endLive() {
	a.liveMu.Lock()
	if a.live != nil {
		a.live.Running = false
	}
	a.live = nil
	a.liveMu.Unlock()
}

// Live 返回某会话正在进行的快照；没有则返回 running=false 的空壳。
// 前端用它判断「我刚打开的会话是不是还在跑」。
func (a *Agent) Live(sessionID string) LiveSnapshot {
	a.liveMu.Lock()
	defer a.liveMu.Unlock()
	if a.live == nil || !a.live.Running || (sessionID != "" && a.live.SessionID != sessionID) {
		return LiveSnapshot{SessionID: sessionID, Running: false, Thoughts: []ThinkEvent{},
			Recalled: []*memory.Memory{}, Tools: []ToolEvent{}}
	}
	// 拷一份出去，避免调用方拿到正在被改写的切片。
	out := *a.live
	out.Thoughts = append([]ThinkEvent{}, a.live.Thoughts...)
	out.Recalled = append([]*memory.Memory{}, a.live.Recalled...)
	out.Tools = append([]ToolEvent{}, a.live.Tools...)
	return out
}

// recordThought 把一条内心活动写进快照。
func (a *Agent) recordThought(stage, text string) {
	a.liveMu.Lock()
	if a.live != nil {
		a.live.Thoughts = append(a.live.Thoughts, ThinkEvent{Stage: stage, Text: text})
	}
	a.liveMu.Unlock()
}

// recordRecall 把一次召回写进快照。
func (a *Agent) recordRecall(m *memory.Memory) {
	a.liveMu.Lock()
	if a.live != nil && m != nil {
		a.live.Recalled = append(a.live.Recalled, m)
	}
	a.liveMu.Unlock()
}

// recordDraft 把流式正文追加进快照。
func (a *Agent) recordDraft(text string) {
	a.liveMu.Lock()
	if a.live != nil {
		a.live.Draft += text
	}
	a.liveMu.Unlock()
}

// recordTool 更新快照里的工具调用（同 id 覆盖）。
func (a *Agent) recordTool(ev ToolEvent) {
	a.liveMu.Lock()
	if a.live != nil {
		off := -1
		for i := range a.live.Tools {
			if a.live.Tools[i].ID == ev.ID {
				off = i
				break
			}
		}
		if off >= 0 {
			a.live.Tools[off] = ev
		} else {
			a.live.Tools = append(a.live.Tools, ev)
		}
	}
	a.liveMu.Unlock()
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
	a.recordThought(stage, text)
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
	// Attachments 是用户随消息附上的文件元数据（不含内容）。
	// 这里只把它们交给模型看，读不读、怎么读由模型调多模态工具决定。
	Attachments []store.Attachment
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
	// 先建快照再落用户消息：前端一旦收到 user 事件就会把界面置成「思考中」，
	// 此时快照必须已经就位，否则重连时拿不到这一轮的进度。
	a.beginLive(req.SessionID)
	defer a.endLive()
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
		SessionID:   req.SessionID,
		Role:        "user",
		Content:     req.Text,
		Attachments: req.Attachments,
	}
	if req.Proactive {
		userMsg.Role = "system"
		userMsg.Content = "（触发：主动开口。" + req.Hint + "）"
	}
	if err := a.db.AppendMessage(ctx, userMsg); err != nil {
		return err
	}
	a.lastActive = start.Unix()
	a.send("user", map[string]any{"id": userMsg.ID, "content": userMsg.Content, "seq": userMsg.Seq,
		"proactive": req.Proactive, "attachments": userMsg.Attachments})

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
			a.recordRecall(m)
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
	llmMsgs := buildHistory(history, a.cfg.Mind.Name, a.cfg.Chat.Modalities)

	content, usage, toolLog, shares, err := a.generate(ctx, systemPrompt, llmMsgs)
	if err != nil {
		// 把错误也变成贾维斯的一句话，而不是抛白屏。
		//
		// 关键：如果失败前已经流式吐出了正文，**不能丢掉它**。
		// 之前唯一的处理是把 content 换成一句错误话术，而错误话术的落库
		// 用的又是那个已经被 cancel 的 ctx（见下面 AppendMessage），
		// 于是这一轮在界面上跑了几十分钟、最后什么都没有——
		// 用户看到的就是「回复整体消失」。现在两条都改：
		// 已经说出来的那半句要留下，落库也不能用已取消的 ctx。
		partial := strings.TrimSpace(content)
		switch {
		case partial != "":
			content = partial + "\n\n（…这一轮中断了：" + err.Error() + "）"
		default:
			content = errorLine(err)
		}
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
		Shares:    shares,
		TokensIn:  usage.PromptTokens,
		TokensOut: usage.CompletionTokens,
		Proactive: req.Proactive,
	}
	// 落库与记忆写入都不能用那个可能已经被取消的 ctx：
	// /api/chat 给了 6 分钟上限，超时正是**最需要**把「跑到哪了」写下来的时刻，
	// 用 ctx 去写库只会得到 context canceled，等同于没写。
	writeCtx := context.WithoutCancel(ctx)
	if err := a.db.AppendMessage(writeCtx, reply); err != nil {
		return err
	}
	a.send("done", DoneEvent{
		MessageID: reply.ID,
		Content:   content,
		Usage:     usage,
		Thought:   reply.Thought,
		Tools:     toolLog,
		Shares:    shares,
		Proactive: reply.Proactive,
	})

	// 首条消息自动命名会话。主动开口的内容不能当标题（那是它说的话，不是用户的话题）。
	if !req.Proactive && (session.MessageCount == 0 || session.Title == "新的对话" || session.Title == "初次见面") {
		_ = a.db.RenameSession(writeCtx, session.ID, store.TrimTitle(req.Text))
	}

	// ---------- ⑤ 记忆编码 + 状态保存 ----------
	a.mu.Lock()
	a.turnNo++
	turn := a.turnNo
	a.mu.Unlock()
	_ = a.mind.Save(writeCtx, state)

	// postTurn 里的内心活动属于后台任务，前端在 done 之后会忽略，
	// 不会重新拉起「思考中」状态。
	go a.postTurn(context.WithoutCancel(ctx), session.ID, req.Text, content,
		appraisal, turn, a.cfg.Memory.ConsolidateEvery)

	return nil
}

// generate 执行带工具循环的流式生成。
func (a *Agent) generate(ctx context.Context, system string, msgs []llm.Message) (string, llm.Usage, []ToolEvent, []store.Share, error) {
	var (
		usage   llm.Usage
		toolLog []ToolEvent
		answer  strings.Builder
		// shares 是本回合它主动分享给用户的资源，随消息一起落库并回给前端。
		shares []store.Share
	)
	toolDefs := make([]llm.Tool, 0, len(a.tools))
	toolMap := map[string]ToolImpl{}
	for _, t := range a.tools {
		toolDefs = append(toolDefs, t.Def)
		toolMap[t.Def.Name] = t
	}

	const maxRoundsDefault = 6
	// maxRounds 是设置里可配的轮数上限（默认 8）。
	// 写死在代码里的时候，一次需要多步排错的活很容易在 6 轮里用尽工具轮次，
	// 于是模型连收尾的话都没机会说——用户看到的就是「干到一半自己停了」。
	maxRounds := a.cfg.Chat.MaxRounds
	if maxRounds <= 0 {
		maxRounds = maxRoundsDefault
	}
	// preamble 收集工具调用轮回里的"前言"（模型说要做什么），
	// 若最终轮模型什么都没说，就用它兜底，避免用户只看到一片空白。
	var preamble []string
	// 循环多跑一轮（round == maxRounds）专门用来「强制收尾」：
	// 之前是把 toolDefs 置空之后就退出了循环，模型根本没有机会就已完成的工作
	// 说一句话——落库的助手消息 content 为空，用户看到的就是「干到一半突然停了」。
	// 这不是模型的问题，是少发了一次请求。
	for round := 0; round <= maxRounds; round++ {
		finalRound := round == maxRounds
		defs := toolDefs
		if finalRound {
			// 收尾轮不再提供工具，逼它把结论说出来。
			defs = nil
		}
		var roundText strings.Builder
		// 推理增量必须整段累积。streaming 的 Thinking 是**字符级碎片**，
		// 逐条 append 再按行 join，会把一段连续思考拆成几十行碎词（实测平均每行 8 字）。
		// 实时界面看的是拼接后的流，所以只有刷新后才暴露这个 bug。
		var roundReasoning strings.Builder
		resp, err := a.chat.Stream(ctx, llm.Request{
			System:          system,
			Messages:        msgs,
			Tools:           defs,
			Temperature:     a.cfg.Chat.Temperature,
			MaxTokens:       a.cfg.Chat.MaxTokens,
			ReasoningEffort: a.cfg.Chat.ReasoningEffort,
		}, func(c llm.Chunk) error {
			if c.Thinking != "" {
				roundReasoning.WriteString(c.Thinking)
				a.send("reasoning", TokenEvent{Text: c.Thinking})
			}
			if c.Text != "" {
				roundText.WriteString(c.Text)
				answer.WriteString(c.Text)
				a.recordDraft(c.Text)
				a.send("token", TokenEvent{Text: c.Text})
			}
			if c.ToolStart != nil {
				st := ToolEvent{ID: c.ToolStart.ID, Name: c.ToolStart.Name}
				a.recordTool(st)
				a.send("tool", st)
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
			return answer.String(), usage, toolLog, shares, err
		}
		usage.PromptTokens += resp.Usage.PromptTokens
		usage.CompletionTokens += resp.Usage.CompletionTokens

		if !resp.Message.HasToolUse() {
			break
		}
		if finalRound {
			// 收尾轮居然还在要工具（说明它把结论当成了工具参数），不再执行，直接结束。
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
			// 模态工具：成功时工具本身不返回任何文本，而是往上下文注入媒体块；
			// 失败时返回值就是失败信息，不注入媒体，也不报错（不中断工具循环）。
			if impl.Attach != nil {
				a.think("tool", "调用 "+tu.ToolName+"…")
				a.recordTool(ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input)})
				a.send("tool", ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input)})
				mctx, mcancel := context.WithTimeout(ctx, 45*time.Second)
				block, failText := impl.Attach(mctx, tu.Input)
				mcancel()
				if block != nil {
					// 空的 tool_result 占位（协议要求每个 tool_use 都要有结果），
					// 真正的「内容」是中下一条 user 消息里的媒体块。
					msgs = append(msgs, toolResultMsg(tu.ToolUseID, "", false))
					msgs = append(msgs, mediaMessage(*block))
					ev := ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input),
						Result: "已注入上下文：" + mediaSummary(*block), Done: true}
					toolLog = append(toolLog, ev)
					a.recordTool(ev)
					a.send("tool", ev)
				} else {
					if strings.TrimSpace(failText) == "" {
						failText = "媒体加载失败（没有更多信息）"
					}
					msgs = append(msgs, toolResultMsg(tu.ToolUseID, failText, true))
					ev := ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input),
						Error: failText, Done: true}
					toolLog = append(toolLog, ev)
					a.recordTool(ev)
					a.send("tool", ev)
				}
				continue
			}
			// 分享工具：把它找到的资源交给用户。成功后返回一份可展示的卡片数据，
			// 同时给模型一句「已送达」的短回执（不要求它复述）。失败同样不报错。
			if impl.Share != nil {
				a.think("tool", "调用 "+tu.ToolName+"…")
				a.recordTool(ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input)})
				a.send("tool", ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input)})
				sctx, scancel := context.WithTimeout(ctx, 45*time.Second)
				sh, failText := impl.Share(sctx, tu.Input)
				scancel()
				if sh != nil {
					shares = append(shares, *sh)
					ack := fmt.Sprintf("已经分享给对方了：「%s」（%s）。对方现在能看到卡片，不需要你在回复里再贴一遍。", sh.Title, sh.Kind)
					msgs = append(msgs, toolResultMsg(tu.ToolUseID, ack, false))
					ev := ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input),
						Result: "已分享：" + sh.Title, Done: true}
					toolLog = append(toolLog, ev)
					a.recordTool(ev)
					a.send("tool", ev)
				} else {
					if strings.TrimSpace(failText) == "" {
						failText = "分享失败（没有更多信息）"
					}
					msgs = append(msgs, toolResultMsg(tu.ToolUseID, failText, true))
					ev := ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input),
						Error: failText, Done: true}
					toolLog = append(toolLog, ev)
					a.recordTool(ev)
					a.send("tool", ev)
				}
				continue
			}
			a.think("tool", "调用 "+tu.ToolName+"…")
			a.recordTool(ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input)})
			a.send("tool", ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input)})
			tctx, cancel := context.WithTimeout(ctx, 40*time.Second)
			out, err := impl.Run(tctx, tu.Input)
			cancel()
			if err != nil {
				out = "工具执行失败: " + err.Error()
				msgs = append(msgs, toolResultMsg(tu.ToolUseID, out, true))
				ev := ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input), Error: err.Error(), Done: true}
				toolLog = append(toolLog, ev)
				a.recordTool(ev)
				a.send("tool", ev)
			} else {
				msgs = append(msgs, toolResultMsg(tu.ToolUseID, out, false))
				ev := ToolEvent{ID: tu.ToolUseID, Name: tu.ToolName, Args: string(tu.Input), Result: truncate(out, 1200), Done: true}
				toolLog = append(toolLog, ev)
				a.recordTool(ev)
				a.send("tool", ev)
			}
		}
	}
	final := strings.TrimSpace(answer.String())
	if final == "" && len(preamble) > 0 {
		final = preamble[len(preamble)-1]
	}
	// 最后兜底：模型把工具跑完却一句话都没说（实测 6 轮全是 bash 就会这样），
	// 这里按实际做过的事写一句概述，绝不让助手消息变成空白气泡。
	if final == "" {
		final = summarizeTurn(toolLog, shares)
	}
	return final, usage, toolLog, shares, nil
}

// summarizeTurn 在模型没有给出任何文字时，用它这一轮实际做的事拼一句话。
// 宁可机械，也不能让用户面对一个空回复。
func summarizeTurn(toolLog []ToolEvent, shares []store.Share) string {
	if len(shares) > 0 {
		names := make([]string, 0, len(shares))
		for _, s := range shares {
			names = append(names, s.Title)
		}
		return "给你放好了：" + strings.Join(names, "、") + "。"
	}
	if len(toolLog) > 0 {
		fail := 0
		for _, t := range toolLog {
			if t.Error != "" {
				fail++
			}
		}
		if fail == len(toolLog) {
			return fmt.Sprintf("我试了 %d 次，全都失败了——细节在上面的工具记录里。", fail)
		}
		return fmt.Sprintf("做完了，一共动了 %d 次工具，细节在上面的记录里。", len(toolLog))
	}
	return "（这一轮我没有想好要说什么。）"
}

func toolResultMsg(id, content string, isErr bool) llm.Message {
	return llm.Message{
		Role: llm.RoleTool,
		Blocks: []llm.Block{{
			Type: llm.BlockToolResult, ResultFor: id, Text: content, IsError: isErr,
		}},
	}
}

// mediaMessage 把媒体块包成一条 user 消息注入上下文。
// 用 user 角色而不是 tool 结果，是因为两家协议对「工具输出」的模态支持都很窄，
// 而 user 消息里的图片 / 音频被所有多模态端点接受。消息本身带一句中性的说明，
// 让模型知道这块东西从哪来，不能说成「用户刚刚发给我的」。
func mediaMessage(b llm.Block) llm.Message {
	caption := b.Caption
	if caption == "" {
		caption = "（上面这份素材是通过工具加载进来的，不是用户刚刚发送的）"
	}
	return llm.Message{Role: llm.RoleUser, Blocks: []llm.Block{
		{Type: llm.BlockText, Text: caption},
		b,
	}}
}

// mediaSummary 给工具事件面板用的人类可读描述。
func mediaSummary(b llm.Block) string {
	size := "远端地址"
	if b.Data != "" {
		size = fmt.Sprintf("%.1fKB base64", float64(len(b.Data))/1024)
	}
	return fmt.Sprintf("%s %s（%s）", b.Type, b.MimeType, size)
}

func buildHistory(msgs []*store.Message, name string, modalities []string) []llm.Message {
	out := make([]llm.Message, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case "user":
			text := m.Content
			if len(m.Attachments) > 0 {
				text += "\n\n" + RenderAttachments(m.Attachments, modalities)
			}
			out = append(out, llm.TextMessage(llm.RoleUser, text))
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
	// 注意：必须合并 Blocks 而不是 PlainText——否则夹在中间的图片 / 音频块
	// 会在合并时被当成纯文本丢掉（多模态就静默失效了）。
	merged := make([]llm.Message, 0, len(out))
	for _, m := range out {
		if n := len(merged); n > 0 && merged[n-1].Role == m.Role {
			merged[n-1].Blocks = append(merged[n-1].Blocks, m.Blocks...)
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
