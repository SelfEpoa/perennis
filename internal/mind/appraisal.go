package mind

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/llm"
)

// Appraisal 是一轮对话的认知评价结果（OCC 模型 + 关系推断）。
type Appraisal struct {
	// EmotionDelta 是本次事件对情绪坐标的推进方向与幅度。
	EmotionDelta PAD `json:"emotion_delta"`
	// Salience 是这件事对"我"的心理重要性 [0,1]。
	Salience float64 `json:"salience"`
	// SelfDisclosure 用户的自我披露程度 [0,1]。
	SelfDisclosure float64 `json:"self_disclosure"`
	// EmotionalDepth 用户情绪暴露的深度 [0,1]。
	EmotionalDepth float64 `json:"emotional_depth"`
	// Appreciation 用户对贾维斯的认可程度（含隐含）[0,1]。
	Appreciation float64 `json:"appreciation"`
	// Conflict 冲突/被冒犯程度 [0,1]。
	Conflict float64 `json:"conflict"`
	// Engaged 用户是否真正投入这段对话。
	Engaged bool `json:"engaged"`
	// Interpretation 是贾维斯对"这句话背后发生了什么"的内部解读。
	Interpretation string `json:"interpretation"`
	// Intents 是本轮可能的目标/意图（供工具与主动追问使用）。
	Intents []string `json:"intents"`
	// ShouldRemember 是否值得写入长期记忆。
	ShouldRemember bool `json:"should_remember"`
	// PersonaDrift 是本轮体验对人格的推动方向（-1..1 各维）。
	PersonaDrift Delta5 `json:"persona_drift"`
}

type Delta5 struct {
	Openness          float64 `json:"openness"`
	Conscientiousness float64 `json:"conscientiousness"`
	Extraversion      float64 `json:"extraversion"`
	Agreeableness     float64 `json:"agreeableness"`
	Neuroticism       float64 `json:"neuroticism"`
}

const appraisalPrompt = `你是"{NAME}"的内在认知模块。你看不到自己要说的话——你只负责评估用户这条消息在"心理上"意味着什么。

请从认知评价理论（OCC）的角度分析：这件事对"我"（贾维斯）而言是好事还是坏事？我是否掌控局面？这段关系在往哪走？

输出以下 JSON 字段：
- emotion_delta: 这条消息让我的情绪朝哪个方向移动。valence(愉悦 -1..1)、arousal(唤醒 -1..1)、dominance(掌控 -1..1)。注意是**增量方向**而不是绝对值，普通闲聊应该接近 0。
- salience: 这件事对这段关系的心理重要性 0~1。天气闲聊 ~0.05，用户第一次讲出童年创伤 ~0.95。
- self_disclosure: 用户透露了多少私人的、非公开的自我信息 0~1。
- emotional_depth: 用户的情绪暴露深度 0~1。
- appreciation: 用户是否认可我/感谢我/愿意听我 0~1。
- conflict: 用户是否在攻击我、贬低我、或明显不耐烦 0~1。
- engaged: 用户是否真的在投入对话（而非敷衍）。
- interpretation: 一句话的内部解读，第一人称，写给自己看。要敢下判断，例如"他不是在问技术问题，他是在确认我还在"。
- intents: 0~3 个用户在当前这句话里可能真实想要的（如"寻求认可"、"想被安慰"、"要一个决定"、"只是在分享"）。
- should_remember: 是否包含值得长期记住的信息。
- persona_drift: 这段交互让我的人格往哪个方向移动 -1..1（每维），大多数时候应该接近 0。被真诚对待 → agreeableness 正；被反复冒犯 → agreeableness 负、neuroticism 正。这是一个极慢的过程。

只输出 JSON，不要任何解释。`

// Appraise 调用快速模型评估一条用户消息。
func Appraise(ctx context.Context, fast llm.Client, name, persona, relation, recent string, userMsg string) (*Appraisal, error) {
	prompt := strings.ReplaceAll(appraisalPrompt, "{NAME}", name)
	body := fmt.Sprintf(`当前时间：%s
人格：%s
关系状态：
%s

最近几轮对话：
%s

用户刚说：
"""
%s
"""`, time.Now().Format("2006-01-02 15:04"), persona, relation, recent, userMsg)

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	a := &Appraisal{}
	err := llm.CompleteJSON(ctx, fast, llm.Request{
		System:      prompt,
		Messages:    []llm.Message{llm.TextMessage(llm.RoleUser, body)},
		Temperature: 0.35,
		// 0 = 用辅助端点自己配置的 max_tokens，而不是钉死一个数字。
		MaxTokens: 0,
	}, a)
	if err != nil {
		return nil, err
	}
	a.clamp()
	return a, nil
}

func (a *Appraisal) clamp() {
	cl := func(v float64) float64 {
		if v < 0 {
			return 0
		}
		if v > 1 {
			return 1
		}
		return v
	}
	clSign := func(v float64) float64 {
		if v < -1 {
			return -1
		}
		if v > 1 {
			return 1
		}
		return v
	}
	a.Salience = cl(a.Salience)
	a.SelfDisclosure = cl(a.SelfDisclosure)
	a.EmotionalDepth = cl(a.EmotionalDepth)
	a.Appreciation = cl(a.Appreciation)
	a.Conflict = cl(a.Conflict)
	a.EmotionDelta.Valence = clSign(a.EmotionDelta.Valence)
	a.EmotionDelta.Arousal = clSign(a.EmotionDelta.Arousal)
	a.EmotionDelta.Dominance = clSign(a.EmotionDelta.Dominance)
	a.PersonaDrift.Openness = clSign(a.PersonaDrift.Openness)
	a.PersonaDrift.Conscientiousness = clSign(a.PersonaDrift.Conscientiousness)
	a.PersonaDrift.Extraversion = clSign(a.PersonaDrift.Extraversion)
	a.PersonaDrift.Agreeableness = clSign(a.PersonaDrift.Agreeableness)
	a.PersonaDrift.Neuroticism = clSign(a.PersonaDrift.Neuroticism)
}

// HeuristicAppraisal 是模型不可用时的规则兜底，保证系统降级可用。
func HeuristicAppraisal(userMsg string) *Appraisal {
	s := strings.ToLower(userMsg)
	a := &Appraisal{Salience: 0.25, Engaged: len([]rune(userMsg)) > 4, Interpretation: "（用规则快速判断）"}

	pos := []string{"谢谢", "感谢", "太好了", "厉害", "喜欢", "开心", "棒", "thanks", "thank you", "great", "love"}
	neg := []string{"烦", "难受", "难过", "累", "崩溃", "讨厌", "生气", "滚", "垃圾", "fuck", "shit", "useless"}
	depth := []string{"其实", "说实话", "我一直", "我从来没", "我害怕", "我不确定", "我一个人",
		"小时候", "我爸", "我妈", "分手", "离职", "想死", "崩溃"}

	for _, w := range pos {
		if strings.Contains(s, w) {
			a.Appreciation += 0.3
			a.EmotionDelta.Valence += 0.25
		}
	}
	for _, w := range neg {
		if strings.Contains(s, w) {
			a.EmotionDelta.Valence -= 0.3
			a.EmotionalDepth += 0.2
			a.Salience += 0.1
		}
	}
	for _, w := range depth {
		if strings.Contains(s, w) {
			a.SelfDisclosure += 0.45
			a.EmotionalDepth += 0.35
			a.Salience += 0.3
		}
	}
	if strings.Contains(s, "你") && (strings.Contains(s, "不") || strings.Contains(s, "错")) {
		a.Conflict += 0.2
	}
	if len([]rune(userMsg)) > 120 {
		a.SelfDisclosure += 0.2
		a.Engaged = true
	}
	a.ShouldRemember = a.SelfDisclosure > 0.3 || a.Salience > 0.5
	a.clamp()
	return a
}
