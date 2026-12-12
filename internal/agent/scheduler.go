package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/memory"
	"github.com/jarvis-agent/jarvis/internal/mind"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// Scheduler 决定贾维斯什么时候主动开口。
//
// 设计依据：Generative Agents (Park et al., 2023) 的 plan/reflect 自主循环，
// 以及人类关系中的"适度主动"——太频繁会被厌烦，太被动会让人觉得不重要。
// 因此用三重约束：空闲时长、冷却时间、每日配额。
type Scheduler struct {
	cfg   *config.Config
	agent *Agent
	db    *store.DB
	mem   *memory.Engine
	mind  *mind.Repo

	stop     chan struct{}
	stopOnce sync.Once
	started  atomic.Bool
}

func NewScheduler(cfg *config.Config, a *Agent, db *store.DB, mem *memory.Engine, mr *mind.Repo) *Scheduler {
	return &Scheduler{cfg: cfg, agent: a, db: db, mem: mem, mind: mr, stop: make(chan struct{})}
}

func (s *Scheduler) Start() {
	if !s.cfg.Proactive.Enabled {
		return
	}
	// 重复 Start 会多出一个永远不退出的协程，每次保存配置就多一个。
	if !s.started.CompareAndSwap(false, true) {
		return
	}
	go s.loop()
}

// Stop 可以重复调用。
//
// 原来直接 close(s.stop)：保存设置会停一次旧的，进程退出时 main 又停一次
// （旧的一直持有同一个 channel），于是 `panic: close of closed channel`
// 直接把进程干掉——日志里 03:48:10 那次就是。
func (s *Scheduler) Stop() {
	s.stopOnce.Do(func() { close(s.stop) })
}

func (s *Scheduler) loop() {
	// 启动后先等一会儿，避免用户刚打开就主动说话。
	timer := time.NewTimer(3 * time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-timer.C:
			s.tick()
			timer.Reset(5 * time.Minute)
		}
	}
}

func (s *Scheduler) tick() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if s.agent.busy.Load() {
		return
	}
	now := time.Now()

	// 条件一：空闲足够久
	lastUser, err := s.lastUserActivity(ctx)
	if err != nil {
		return
	}
	if lastUser.IsZero() {
		return // 从未对话过，不该主动
	}
	idle := now.Sub(lastUser)
	if idle < time.Duration(s.cfg.Proactive.MinIdleMinutes)*time.Minute {
		return
	}

	// 条件二：与上次主动开口间隔够久
	lastPro, err := s.lastProactive(ctx)
	if err == nil && now.Sub(lastPro) < time.Duration(s.cfg.Proactive.CooldownMinutes)*time.Minute {
		return
	}

	// 条件三：今日配额
	if s.todayProactiveCount(ctx) >= s.cfg.Proactive.DailyQuota {
		return
	}

	// 条件四：关系要够近。陌生人不会主动找人聊天。
	state, err := s.mind.Load(ctx)
	if err != nil {
		return
	}
	if state.Rel.Familiarity < 0.15 && state.Rel.Intimacy < 0.2 {
		return
	}
	// 深夜不打扰
	hour := now.Hour()
	if hour >= 1 && hour < 8 {
		return
	}

	hint := s.buildHint(ctx, state, idle)
	if hint == "" {
		return
	}

	session, err := s.db.LatestSession(ctx)
	if err != nil {
		return
	}
	s.agent.send("proactive_start", map[string]any{"hint": hint})
	if err := s.agent.Turn(ctx, TurnRequest{
		SessionID: session.ID,
		Text:      hint,
		Proactive: true,
		Hint:      hint,
	}); err != nil {
		return
	}
	_, _ = s.db.SQL().ExecContext(ctx,
		`INSERT INTO proactive_log(created_at, content, reason) VALUES(?,?,?)`,
		now.Unix(), "主动开口", hint)
}

// buildHint 为主动开口找由头。由头必须具体，泛泛的"在吗"没有价值。
func (s *Scheduler) buildHint(ctx context.Context, st *mind.State, idle time.Duration) string {
	var candidates []string

	// 1) 未完成的 goal
	goals, _ := s.mem.Retrieve(ctx, memory.Query{
		Text:  "计划 目标 决定 打算 要做 待办",
		K:     4,
		Kinds: []memory.Kind{memory.KindGoal},
	})
	for _, g := range goals {
		if time.Since(time.Unix(g.UpdatedAt, 0)) > 12*time.Hour {
			candidates = append(candidates, "他之前提过："+truncate(g.Content, 100)+"，可以问问进展")
		}
	}

	// 2) 最近的高重要性记忆（可能值得关心）
	recent, _ := s.mem.Recent(ctx, 6)
	for _, m := range recent {
		if m.Importance >= 0.7 && m.Kind != memory.KindGoal {
			candidates = append(candidates, "你还记得："+truncate(m.Content, 90))
		}
	}

	// 3) 时间因素
	if idle > 72*time.Hour {
		candidates = append(candidates, fmt.Sprintf("已经 %d 天没联系了，可以直接说这一点", int(idle.Hours()/24)))
	} else if idle > 12*time.Hour {
		candidates = append(candidates, "隔了半天多，可以轻轻打个招呼")
	}

	// 4) 关系阶段
	if st.Rel.Intimacy > 0.5 && len(candidates) == 0 {
		candidates = append(candidates, "你们关系不错，随便分享一点你注意到的关于他的模式")
	}

	if len(candidates) == 0 {
		return ""
	}
	// 每次只取一个由头，避免主动消息像任务清单。
	return candidates[time.Now().UnixNano()%int64(len(candidates))]
}

func (s *Scheduler) lastUserActivity(ctx context.Context) (time.Time, error) {
	var ts int64
	err := s.db.SQL().QueryRowContext(ctx,
		`SELECT COALESCE(MAX(created_at), 0) FROM messages WHERE role = 'user'`).Scan(&ts)
	if err != nil {
		return time.Time{}, err
	}
	if ts == 0 {
		return time.Time{}, nil
	}
	return time.Unix(ts, 0), nil
}

func (s *Scheduler) lastProactive(ctx context.Context) (time.Time, error) {
	var ts int64
	err := s.db.SQL().QueryRowContext(ctx,
		`SELECT COALESCE(MAX(created_at), 0) FROM messages WHERE proactive = 1`).Scan(&ts)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(ts, 0), nil
}

// todayProactiveCount 统计本地时区「今天」已主动开口的次数。
// 注意：不能用 Truncate(24h) —— 那是 UTC 截断，会让「今天」按 UTC 零点切，
// 在东八区会错 8 小时。这里显式构造本地零点。
func (s *Scheduler) todayProactiveCount(ctx context.Context) int {
	now := time.Now()
	startOfDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var n int
	_ = s.db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages WHERE proactive = 1 AND created_at >= ?`,
		startOfDay.Unix()).Scan(&n)
	return n
}

// TriggerNow 手动触发一次主动开口（调试/演示用）。
// 与 tick 不同：它跳过空闲时长、冷却、配额等闸门，但仍保留
// 「深更半夜不打扰」和「关系太浅不主动」两条保护，
// 因为那两条属于人设合理性问题，而前者只是频率控制。
func (s *Scheduler) TriggerNow(ctx context.Context) error {
	if s.agent.busy.Load() {
		return fmt.Errorf("正在对话中")
	}
	state, err := s.mind.Load(ctx)
	if err != nil {
		return err
	}
	session, err := s.db.LatestSession(ctx)
	if err != nil {
		return err
	}

	hint := s.buildHint(ctx, state, 6*time.Hour)
	if hint == "" {
		// 没有由头时，给一个中性的开场线索，而不是放弃。
		hint = "你安静了一会儿，可以简单说一句你现在注意到的关于他的事"
	}

	s.agent.send("proactive_start", map[string]any{"hint": hint, "manual": true})
	err = s.agent.Turn(ctx, TurnRequest{
		SessionID: session.ID,
		Text:      hint,
		Proactive: true,
		Hint:      hint,
	})
	if err != nil {
		return err
	}
	_, _ = s.db.SQL().ExecContext(ctx,
		`INSERT INTO proactive_log(created_at, content, reason) VALUES(?,?,?)`,
		time.Now().Unix(), "手动触发", hint)
	return nil
}

var _ = json.Marshal
var _ = strings.TrimSpace
