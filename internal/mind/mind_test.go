package mind

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jarvis-agent/jarvis/internal/store"
)

func TestDefaultStateIsSane(t *testing.T) {
	s := DefaultState()
	if s.Persona.Conscientiousness < 0.7 {
		t.Error("贾维斯应当高度尽责")
	}
	if s.Rel.Intimacy > 0.3 {
		t.Error("初始关系应当是陌生人")
	}
	if s.TrustTier() != "初识" {
		t.Errorf("初始关系阶段错误: %s", s.TrustTier())
	}
	base := Baseline(s.Persona)
	if math.Abs(s.Mood.Valence-base.Valence) > 1e-9 {
		t.Error("初始情绪应当等于人格基线")
	}
}

func TestMoodDecaysToBaseline(t *testing.T) {
	s := DefaultState()
	base := Baseline(s.Persona)
	// 人为把情绪推到极端
	s.Mood = PAD{Valence: 1, Arousal: 1, Dominance: 1}
	s.Updated = time.Now().Unix()

	// 12 小时后应当显著回落
	s.DecayMood(s.Updated + 12*3600)
	if s.Mood.Valence > 0.85 {
		t.Fatalf("12 小时后情绪应回落，实际 %.3f", s.Mood.Valence)
	}
	// 一周后应当基本回到基线
	s.DecayMood(s.Updated + 7*24*3600)
	if math.Abs(s.Mood.Valence-base.Valence) > 0.05 {
		t.Fatalf("一周后应回到基线 %.3f，实际 %.3f", base.Valence, s.Mood.Valence)
	}
}

func TestApplyDeltaSaturates(t *testing.T) {
	s := DefaultState()
	s.Mood = PAD{}
	// 连续施加正向冲击，不应超过 1
	for i := 0; i < 20; i++ {
		s.ApplyDelta(PAD{Valence: 0.5}, 1.0)
	}
	if s.Mood.Valence > 1.0001 {
		t.Fatalf("情绪越界: %f", s.Mood.Valence)
	}
	if s.Mood.Valence < 0.5 {
		t.Fatalf("情绪应有累积: %f", s.Mood.Valence)
	}

	// 惯性：已经很高时，同样冲击带来的增量应更小
	before := s.Mood.Valence
	s.ApplyDelta(PAD{Valence: 0.5}, 1.0)
	gain := s.Mood.Valence - before
	if gain > 0.15 {
		t.Fatalf("高情绪下应有惯性抑制，实际增量 %.3f", gain)
	}
}

func TestRelationshipGrowsWithIntimacy(t *testing.T) {
	s := DefaultState()
	before := s.Rel.Intimacy
	// 用户深度自我披露
	for i := 0; i < 5; i++ {
		s.UpdateRelationship(0.9, 0.8, 0.5, 0, true)
	}
	if s.Rel.Intimacy <= before {
		t.Fatal("自我披露应提升亲密度")
	}
	if s.Rel.Familiarity < 0.2 {
		t.Fatalf("互动应提升熟悉度: %.3f", s.Rel.Familiarity)
	}

	// 反复冲突应降低信任
	beforeTrust := s.Rel.Trust
	for i := 0; i < 5; i++ {
		s.UpdateRelationship(0, 0, 0, 0.9, false)
	}
	if s.Rel.Trust >= beforeTrust {
		t.Fatal("冲突应降低信任")
	}
	// 但不应归零
	if s.Rel.Trust < 0 {
		t.Fatal("信任不应为负")
	}
}

func TestTrustTierProgression(t *testing.T) {
	s := DefaultState()
	tiers := []string{}
	steps := []Relationship{
		{Familiarity: 0.02, Intimacy: 0.05},
		{Familiarity: 0.3, Intimacy: 0.2},
		{Familiarity: 0.5, Intimacy: 0.45},
		{Familiarity: 0.7, Intimacy: 0.65},
		{Familiarity: 0.9, Intimacy: 0.9},
	}
	for _, r := range steps {
		s.Rel = r
		tiers = append(tiers, s.TrustTier())
	}
	want := []string{"初识", "熟悉", "信任", "亲近", "知己"}
	for i := range want {
		if tiers[i] != want[i] {
			t.Errorf("第 %d 阶段: got %s want %s", i, tiers[i], want[i])
		}
	}
}

func TestDriftIsSlowAndBounded(t *testing.T) {
	s := DefaultState()
	start := s.Persona.Agreeableness
	for i := 0; i < 100; i++ {
		s.Drift(BigFive{Agreeableness: 1}, 0.003)
	}
	delta := s.Persona.Agreeableness - start
	if delta <= 0 {
		t.Fatal("持续正向体验应提升宜人性")
	}
	if delta > 0.4 {
		t.Fatalf("人格漂移过快: %.3f", delta)
	}
	if s.Persona.Agreeableness > 0.95 {
		t.Fatalf("人格越界: %.3f", s.Persona.Agreeableness)
	}
}

func TestToneReflectsIntimacy(t *testing.T) {
	stranger := DefaultState()
	cold := stranger.Tone()
	if !strings.Contains(cold, "距离感") {
		t.Errorf("陌生人关系应强调距离感: %s", cold)
	}

	close := DefaultState()
	close.Rel.Intimacy = 0.8
	close.Rel.Trust = 0.8
	close.Rel.Familiarity = 0.8
	warm := close.Tone()
	if !strings.Contains(warm, "熟") {
		t.Errorf("亲密关系应允许更亲近的表达: %s", warm)
	}
	if !strings.Contains(warm, "过去说过的事") {
		t.Errorf("高信任应允许主动提及过往: %s", warm)
	}
}

func TestMoodLabels(t *testing.T) {
	cases := []struct {
		mood PAD
		want string
	}{
		{PAD{0.8, 0.5, 0.5}, "兴致高涨"},
		{PAD{-0.8, -0.5, -0.5}, "沉重"},
		{PAD{0.2, 0.0, 0.0}, "平稳"},
	}
	for _, c := range cases {
		s := DefaultState()
		s.Mood = c.mood
		if got := s.MoodLabel(); got != c.want {
			t.Errorf("mood %+v: got %s want %s", c.mood, got, c.want)
		}
	}
}

func TestPersonaTextIncludesSignatures(t *testing.T) {
	s := DefaultState()
	txt := s.PersonaText()
	if !strings.Contains(txt, "行为签名") {
		t.Error("人格描述应包含行为签名（CAPS if-then）")
	}
	if !strings.Contains(txt, "大五") {
		t.Error("应提及大五人格")
	}
	if len([]rune(txt)) < 200 {
		t.Errorf("人格描述过短: %d 字", len([]rune(txt)))
	}
}

func TestHeuristicAppraisal(t *testing.T) {
	pos := HeuristicAppraisal("谢谢你，太厉害了")
	if pos.Appreciation <= 0 || pos.EmotionDelta.Valence <= 0 {
		t.Errorf("正面评价识别失败: %+v", pos)
	}

	deep := HeuristicAppraisal("说实话，我一直害怕一个人待着")
	if deep.SelfDisclosure < 0.3 {
		t.Errorf("自我披露识别失败: %+.2f", deep.SelfDisclosure)
	}
	if deep.Salience < 0.4 {
		t.Errorf("重要性评估过低: %.2f", deep.Salience)
	}

	neutral := HeuristicAppraisal("今天几号")
	if neutral.Salience > 0.5 {
		t.Errorf("闲聊不应高重要性: %.2f", neutral.Salience)
	}
}

func TestRepoPersistsState(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewRepo(db)
	ctx := context.Background()

	// 首次加载应创建默认状态
	st, err := repo.Load(ctx)
	if err != nil {
		t.Fatalf("首次加载: %v", err)
	}
	st.Rel.Intimacy = 0.66
	st.Mood.Valence = 0.42
	st.Turns = 17
	if err := repo.Save(ctx, st); err != nil {
		t.Fatalf("保存: %v", err)
	}

	got, err := repo.Load(ctx)
	if err != nil {
		t.Fatalf("重新加载: %v", err)
	}
	if math.Abs(got.Rel.Intimacy-0.66) > 1e-6 {
		t.Errorf("亲密度未持久化: %f", got.Rel.Intimacy)
	}
	if got.Turns != 17 {
		t.Errorf("回合数未持久化: %d", got.Turns)
	}

	hist, err := repo.History(ctx, 10)
	if err != nil {
		t.Fatalf("历史: %v", err)
	}
	if len(hist) == 0 {
		t.Error("应有每日快照")
	}
}
