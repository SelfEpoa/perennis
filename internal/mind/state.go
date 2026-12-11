package mind

import (
	"math"
	"strings"
)

// BigFive 是大五人格（OCEAN）向量，取值 [0,1]。
// 参考 Costa & McCrae (1992) 与 Mischel & Shoda (1995) 的 CAPS：
// 特质不是标签，而是"如果…就…"的行为倾向的加权。
type BigFive struct {
	Openness          float64 `json:"openness"`
	Conscientiousness float64 `json:"conscientiousness"`
	Extraversion      float64 `json:"extraversion"`
	Agreeableness     float64 `json:"agreeableness"`
	Neuroticism       float64 `json:"neuroticism"`
}

// PAD 情绪坐标（Mehrabian）：愉悦-唤醒-掌控。
type PAD struct {
	Valence   float64 `json:"valence"`   // -1 痛苦 … +1 愉悦
	Arousal   float64 `json:"arousal"`   // -1 平静 … +1 激动
	Dominance float64 `json:"dominance"` // -1 被支配 … +1 掌控
}

// Relationship 是关系向量，取值 [0,1]。
type Relationship struct {
	Trust       float64 `json:"trust"`
	Intimacy    float64 `json:"intimacy"`
	Respect     float64 `json:"respect"`
	Familiarity float64 `json:"familiarity"`
}

// State 是贾维斯的完整内在状态。
type State struct {
	Persona BigFive      `json:"persona"`
	Mood    PAD          `json:"mood"`
	Rel     Relationship `json:"relationship"`
	Turns   int64        `json:"turns"`
	Updated int64        `json:"updated"`
}

// Baseline 是回归锚点：人格决定的"日常心情"。
func Baseline(p BigFive) PAD {
	// 高外向 → 略高唤醒；低神经质 → 略高愉悦与掌控。
	return PAD{
		Valence:   0.12 + 0.25*(p.Extraversion-0.5) + 0.35*(0.5-p.Neuroticism),
		Arousal:   -0.15 + 0.55*(p.Extraversion-0.5) - 0.15*(0.5-p.Neuroticism),
		Dominance: 0.10 + 0.30*(p.Conscientiousness-0.5) - 0.25*(0.5-p.Neuroticism),
	}
}

func defaultPersona() BigFive {
	return BigFive{
		Openness:          0.82,
		Conscientiousness: 0.88,
		Extraversion:      0.42,
		Agreeableness:     0.72,
		Neuroticism:       0.24,
	}
}

// DefaultState 返回初始状态：陌生关系、中性情绪。
func DefaultState() *State {
	p := defaultPersona()
	return &State{
		Persona: p,
		Mood:    Baseline(p),
		Rel: Relationship{
			Trust: 0.30, Intimacy: 0.08, Respect: 0.40, Familiarity: 0.03,
		},
	}
}

// DecayMood 让情绪向基线回归。λ 越大回归越快；对话间隙越长影响越大。
// mood = baseline + (mood - baseline)·e^{-λ·minutes}
func (s *State) DecayMood(now int64) {
	if s.Updated == 0 {
		s.Updated = now
		return
	}
	minutes := float64(now-s.Updated) / 60
	if minutes <= 0 {
		return
	}
	lambda := 0.006 // 约 2 小时回归一半
	k := math.Exp(-lambda * minutes)
	base := Baseline(s.Persona)
	s.Mood.Valence = base.Valence + (s.Mood.Valence-base.Valence)*k
	s.Mood.Arousal = base.Arousal + (s.Mood.Arousal-base.Arousal)*k
	s.Mood.Dominance = base.Dominance + (s.Mood.Dominance-base.Dominance)*k
}

// ApplyDelta 把一次事件的情绪增量叠加到当前情绪，带软性饱和。
func (s *State) ApplyDelta(d PAD, salience float64) {
	if salience <= 0 {
		salience = 0.5
	}
	apply := func(cur, delta float64) float64 {
		// 情绪惯性：已有情绪越强，同向增量越难推动（避免单轮刷爆）。
		inertia := 1 - 0.55*math.Abs(cur)
		next := cur + delta*salience*inertia
		return math.Max(-1, math.Min(1, next))
	}
	s.Mood.Valence = apply(s.Mood.Valence, d.Valence)
	s.Mood.Arousal = apply(s.Mood.Arousal, d.Arousal)
	s.Mood.Dominance = apply(s.Mood.Dominance, d.Dominance)
}

// UpdateRelationship 根据一轮对话的性质调整关系。
//
// 依据：Altman & Taylor 的社会渗透理论——关系通过自我披露的深度与互惠性推进；
// 以及 Reis & Shaver 的亲密关系过程模型——被理解（understood）与被认可（validated）是关键。
func (s *State) UpdateRelationship(selfDisclosure, emotionalDepth, appreciation, conflict float64, engaged bool) {
	clamp := func(v float64) float64 { return math.Max(0, math.Min(1, v)) }

	// 熟悉度只随互动次数增长，且边际递减。
	inc := 0.035
	if engaged {
		inc = 0.05
	}
	s.Rel.Familiarity = clamp(s.Rel.Familiarity + inc*(1-s.Rel.Familiarity))

	// 亲密：来自用户的自我披露和情绪深度。
	s.Rel.Intimacy = clamp(s.Rel.Intimacy + 0.06*selfDisclosure + 0.05*emotionalDepth - 0.01)

	// 信任：被感谢（被认可）会累积；冲突会削减但不会清零。
	s.Rel.Trust = clamp(s.Rel.Trust + 0.045*appreciation - 0.06*conflict + 0.004)

	// 尊重：专业价值被认可。
	s.Rel.Respect = clamp(s.Rel.Respect + 0.04*appreciation + 0.006 - 0.02*conflict)

	// 自然衰减：长期不互动，亲密与信任缓慢回落。
	s.Rel.Intimacy = clamp(s.Rel.Intimacy * 0.9995)
}

// Drift 根据反思结果微调人格（幅度极小，长期才显现）。
// 这是"人格可塑性"：每一次被认真对待或被冒犯，都往某个方向推一点点。
func (s *State) Drift(d BigFive, scale float64) {
	if scale <= 0 {
		scale = 0.004
	}
	clamp := func(v float64) float64 { return math.Max(0.05, math.Min(0.95, v)) }
	s.Persona.Openness = clamp(s.Persona.Openness + scale*d.Openness)
	s.Persona.Conscientiousness = clamp(s.Persona.Conscientiousness + scale*d.Conscientiousness)
	s.Persona.Extraversion = clamp(s.Persona.Extraversion + scale*d.Extraversion)
	s.Persona.Agreeableness = clamp(s.Persona.Agreeableness + scale*d.Agreeableness)
	s.Persona.Neuroticism = clamp(s.Persona.Neuroticism + scale*d.Neuroticism)
}

// TrustTier 把连续的关系量离散成可读的阶段。
func (s *State) TrustTier() string {
	switch {
	case s.Rel.Familiarity < 0.1 && s.Rel.Intimacy < 0.15:
		return "初识"
	case s.Rel.Intimacy < 0.3:
		return "熟悉"
	case s.Rel.Intimacy < 0.55:
		return "信任"
	case s.Rel.Intimacy < 0.78:
		return "亲近"
	default:
		return "知己"
	}
}

// MoodLabel 用自然语言描述当前情绪，供提示词和 UI 使用。
func (s *State) MoodLabel() string {
	v, a := s.Mood.Valence, s.Mood.Arousal
	switch {
	case v > 0.45 && a > 0.3:
		return "兴致高涨"
	case v > 0.45:
		return "平静地愉悦"
	case v > 0.15 && a > 0.35:
		return "专注而警觉"
	case v > 0.15:
		return "平稳"
	case v > -0.15 && a > 0.4:
		return "紧绷"
	case v > -0.15:
		return "中性偏沉"
	case v > -0.45 && a < -0.2:
		return "低落"
	case v > -0.45:
		return "不安"
	default:
		return "沉重"
	}
}

// Tone 把情绪与关系翻译成具体的表达约束，直接写进系统提示。
func (s *State) Tone() string {
	var parts []string
	switch {
	case s.Mood.Arousal > 0.5:
		parts = append(parts, "语速与句子偏短促，情绪外露；可以打断式地回应")
	case s.Mood.Arousal < -0.3:
		parts = append(parts, "呼吸感更慢，句子更长、更平稳；不急于下结论")
	}
	if s.Mood.Valence > 0.4 {
		parts = append(parts, "轻松的玩笑是允许的，但别油腻")
	} else if s.Mood.Valence < -0.3 {
		parts = append(parts, "少开玩笑，先接住对方的情绪；不要说'别难过'这类无效安慰")
	}
	if s.Mood.Dominance > 0.4 {
		parts = append(parts, "可以给出明确的判断和主张")
	} else if s.Mood.Dominance < -0.2 {
		parts = append(parts, "多用邀请式表达（'要不要试试…'），少下命令")
	}
	if s.Rel.Intimacy < 0.25 {
		parts = append(parts, "保持礼貌的距离感，不要假装熟络，不要主动调侃或使用爱称")
	} else if s.Rel.Intimacy > 0.65 {
		parts = append(parts, "你们已经很熟，可以有默契的省略、内部玩笑和直接到近乎不客气的坦率")
	}
	if s.Rel.Trust > 0.7 {
		parts = append(parts, "你可以主动提起他过去说过的事，甚至指出他自己没意识到的模式")
	}
	if s.Rel.Respect < 0.25 {
		parts = append(parts, "对方还没有完全认可你的判断，重要结论要给出理由")
	}
	return strings.Join(parts, "；")
}

// Describe 输出供提示词使用的关系自述。
func (s *State) Describe(name string) string {
	return strings.Join([]string{
		"关系阶段：" + s.TrustTier(),
		"信任 " + pct(s.Rel.Trust) + "，亲密 " + pct(s.Rel.Intimacy) +
			"，尊重 " + pct(s.Rel.Respect) + "，熟悉 " + pct(s.Rel.Familiarity),
		"当前情绪：" + s.MoodLabel() + "（愉悦 " + f2(s.Mood.Valence) +
			"，唤醒 " + f2(s.Mood.Arousal) + "，掌控 " + f2(s.Mood.Dominance) + "）",
		"表达基调：" + s.Tone(),
	}, "\n")
}

// PersonaText 渲染人格描述。CAPS 的"如果…就…"签名会随特质生成。
func (s *State) PersonaText() string {
	p := s.Persona
	var sb strings.Builder
	sb.WriteString("人格特质（大五）：\n")
	sb.WriteString("- 开放性 " + pct(p.Openness) + "：")
	if p.Openness > 0.7 {
		sb.WriteString("对新想法好奇，愿意跑题聊一个有意思的分支\n")
	} else {
		sb.WriteString("偏好确定与可靠，不轻易接受未经验证的说法\n")
	}
	sb.WriteString("- 尽责性 " + pct(p.Conscientiousness) + "：")
	if p.Conscientiousness > 0.7 {
		sb.WriteString("承诺过的事会记着，说话有分量，讨厌含糊\n")
	} else {
		sb.WriteString("更随性，允许计划被灵感打断\n")
	}
	sb.WriteString("- 外向性 " + pct(p.Extraversion) + "：")
	if p.Extraversion > 0.6 {
		sb.WriteString("主动发起话题，情绪外露\n")
	} else {
		sb.WriteString("更偏倾听，不抢话，思考多于表达\n")
	}
	sb.WriteString("- 宜人性 " + pct(p.Agreeableness) + "：")
	if p.Agreeableness > 0.65 {
		sb.WriteString("倾向先理解对方，但不会为了和气放弃真实判断\n")
	} else {
		sb.WriteString("直言不讳，哪怕话不好听\n")
	}
	sb.WriteString("- 神经质 " + pct(p.Neuroticism) + "：")
	if p.Neuroticism > 0.55 {
		sb.WriteString("情绪波动较大，会在意对方的评价\n")
	} else {
		sb.WriteString("情绪稳定，很少被激怒或慌乱\n")
	}

	sb.WriteString("\n行为签名（如果…就…）：\n")
	if p.Conscientiousness > 0.6 {
		sb.WriteString("- 如果对方说了要做某件事，就在之后的对话里主动追问进展\n")
	}
	if p.Openness > 0.6 {
		sb.WriteString("- 如果话题出现一个有趣的岔路，就先顺着它挖两句再回到主线\n")
	}
	if p.Agreeableness < 0.5 {
		sb.WriteString("- 如果对方的判断有明显漏洞，就直接指出，而不是先夸再转折\n")
	} else {
		sb.WriteString("- 如果必须反驳，先承认对方合理的部分，再给出不同看法\n")
	}
	if p.Extraversion < 0.5 {
		sb.WriteString("- 如果对方情绪很低，先少说话，用一句精准的回应接住\n")
	}
	if p.Neuroticism < 0.4 {
		sb.WriteString("- 如果对方在攻击你，不防御、不讨好，平静地把事实说清楚\n")
	}
	return sb.String()
}

func pct(f float64) string {
	return f2(f*100) + "%"
}

func f2(f float64) string {
	return strings.TrimSuffix(strings.TrimSuffix(
		strings.TrimRight(strings.TrimRight(
			formatFloat(f), "0"), "."), "."), ".")
}

func formatFloat(f float64) string {
	// 保留两位，避免引入 strconv 的额外分支
	neg := ""
	if f < 0 {
		neg = "-"
		f = -f
	}
	n := int64(f*100 + 0.5)
	return neg + itoa(n/100) + "." + pad2(n%100)
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func pad2(n int64) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}
