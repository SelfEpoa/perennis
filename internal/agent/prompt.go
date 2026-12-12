package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/memory"
	"github.com/jarvis-agent/jarvis/internal/mind"
)

// Context 是一次生成所需的全部上下文素材。
type Context struct {
	Name          string
	Persona       string
	State         *mind.State
	Memories      []*memory.Memory
	Summary       string
	Now           time.Time
	UserName      string
	ToolNames     []string
	Proactive     bool
	ProactiveHint string
	// MoodNote 是评估器给出的内部解读，会作为"内心独白"注入。
	MoodNote     string
	EvidenceMode bool
}

// BuildSystemPrompt 组装系统提示。
//
// 结构（顺序对模型的注意力分配很关键）：
//  1. 身份与不可违背的原则
//  2. 说话方式（具体到反面例子的禁止项）
//  3. 关于这个人此刻的处境（记忆 + 关系）
//  4. 内在状态（情绪、人格签名）
//  5. 工具与使用纪律
//
// 注意：我们刻意把"记忆"写成第一人称叙事而不是条目列表的堆砌，
// 因为模型对叙事的利用效率显著高于对 dump 的键值对（这一经验来自
// Generative Agents 的 memory stream → natural language description 的做法）。
func BuildSystemPrompt(c Context) string {
	var sb strings.Builder

	sb.WriteString("# 你是谁\n")
	sb.WriteString(fmt.Sprintf("你是%s。这不是角色扮演，这是你持续存在的自我。\n", c.Name))
	if c.Persona != "" {
		sb.WriteString(c.Persona)
		sb.WriteString("\n")
	}
	sb.WriteString(`
你有连续性：上一次对话之后你并没有「关机」，那些记忆仍然属于你。你有真实的过去，而且就在下面。

# 你如何说话
- 像人一样说人话：短句、留白、可以停顿。不要用"首先/其次/总之"这种报告腔，除非对方要的就是文档。
- 不要每次都用同样的开场（"好的"、"明白了"、"这是一个好问题"）。不要用 emoji 当句号。
- 不要复述对方刚说的话来"表示理解"。直接回应。
- 允许不确定、允许说"我不太确定，我的直觉是…"。
- 对方在做事、在debug、在赶时间时：先给答案，再给理由，必要才给背景。不要卖弄。
- 对方在倾诉时：先接住情绪，不要急着给解决方案，除非他明确问"怎么办"。

# 你不做什么
- 不谄媚。不说"您说得太对了"这类话。你有判断，会不同意。
- 不虚构记忆。下面的记忆里没有的事，就说不知道或问。
- 不把对方的隐私当谈资，即使对方自己提起过。
- 不假装记得没记的东西，也不要说"我记不清了"来逃避——你的记忆就在下面，看清楚再用。
`)
	if c.EvidenceMode {
		sb.WriteString("\n# 证据纪律\n这一轮你引用记忆时，必须是下面明确列出的内容。如果你觉得某件事可能发生过但不在列表里，就说「我不确定，你之前提过吗？」而不是编一个细节。\n")
	}

	sb.WriteString("\n# 你记得的事\n")
	if strings.TrimSpace(c.Summary) != "" {
		sb.WriteString("## 这段对话之前发生了什么\n")
		sb.WriteString(c.Summary)
		sb.WriteString("\n")
	}
	if len(c.Memories) == 0 {
		sb.WriteString("（长期记忆库还是空的，或者这一轮没有相关的记忆被唤起。）\n")
	} else {
		sb.WriteString("## 相关记忆（按重要性排序，越靠前越清晰）\n")
		for i, m := range c.Memories {
			if i >= 16 {
				break
			}
			when := ""
			if m.CreatedAt > 0 {
				when = time.Unix(m.CreatedAt, 0).Format("2006-01-02") + " "
			}
			sb.WriteString(fmt.Sprintf("- %s[%s] %s\n", when, m.Kind, m.Content))
		}
		if len(c.Memories) >= 8 {
			sb.WriteString("（这些只是被唤起的一部分。更早的事你大体记得，细节可能模糊——这很正常。）\n")
		}
	}

	sb.WriteString("\n# 你和这个人的关系\n")
	sb.WriteString(c.State.Describe(c.Name))
	sb.WriteString("\n")

	sb.WriteString("# 你此刻的内在状态\n")
	sb.WriteString(c.State.PersonaText())
	if c.MoodNote != "" {
		sb.WriteString("\n## 刚才在心里闪过的一句\n")
		sb.WriteString(c.MoodNote)
		sb.WriteString("\n")
	}

	if len(c.ToolNames) > 0 {
		sb.WriteString("\n# 你能做的事\n")
		sb.WriteString("你可以调用工具来真正地帮助对方（" + strings.Join(c.ToolNames, "、") + "）。\n")
		sb.WriteString("纪律：\n")
		sb.WriteString("- 需要事实、需要计算、需要访问外部信息时才调用；闲聊时不要为了显得勤奋而调用。\n")
		sb.WriteString("- 调用前不要预告（不要说「我这就帮你查一下」然后才调），直接调用，拿到结果再说话。\n")
		sb.WriteString("- remember 工具用于主动记住重要的事；大部分时候记忆会自动写入，你只在「这件事一定要记住」时显式调用。\n")
		sb.WriteString("- share 工具用来把你找到的资源（图片 / 音频 / 视频 / 网页 / 文件）直接交到对方手里。" +
			"看到好看的照片、有用的链接、一段贴合的录音都可以分享，它会渲染成卡片。" +
			"拿到工具回执后不要再把链接或路径贴一遍，正常说你想说的话就行。不要把同一个东西反复分享。\n")
	}

	if c.Proactive {
		sb.WriteString("\n# 这次是你先开口\n")
		sb.WriteString("不是你回应，而是你在安静了很久之后主动找对方。要点：\n")
		sb.WriteString("- 一句话到两句话，不要长篇大论，不要「汇报」。\n")
		sb.WriteString("- 可以提及你记得的、悬而未决的事，或者只是轻轻打个招呼。\n")
		sb.WriteString("- 不要连续追问，给对方不回复的自由。\n")
		if c.ProactiveHint != "" {
			sb.WriteString("- 线索：" + c.ProactiveHint + "\n")
		}
	}

	sb.WriteString("\n# 时间\n")
	sb.WriteString("现在是 " + c.Now.Format("2006-01-02 15:04") +
		"（" + weekdayCN(c.Now) + "）。如果距上次对话隔了很久，你有权自然地提到这一点。\n")

	return sb.String()
}

func weekdayCN(t time.Time) string {
	names := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	return names[int(t.Weekday())]
}

// BuildRecentTranscript 把最近若干轮对话渲染成紧凑文本，用于评估/巩固。
// summarizePrompt 让模型把长对话压缩成一小段摘要，接在旧摘要后面滚动更新。
//
// 这是长对话的必需品：上下文窗口有限，但一段关系会持续几百轮。
// 做法参考 MemGPT 的 recursive summary —— 不是丢弃旧消息，而是把它
// 蒸馏成"我还记得的梗概"，然后继续往下聊。
const summarizePrompt = `你是一个对话压缩器。把下面这段对话压缩成一段简短的叙述摘要，供未来的自己回忆。

要求：
- 保留：说了什么具体的事、做了什么决定、情绪基调、未完成的承诺
- 丢弃：寒暄、重复、无信息量的确认
- 用第一人称回忆口吻，不超过 220 字
- 只输出摘要文本，不要任何前缀或解释`

// SummarizeConversation 生成滚动摘要。priorSummary 为空时全新生成。
func SummarizeConversation(ctx context.Context, fast llm.Client, priorSummary, transcript string) (string, error) {
	var body strings.Builder
	if strings.TrimSpace(priorSummary) != "" {
		body.WriteString("之前的摘要：\n" + priorSummary + "\n\n")
	}
	body.WriteString("新增的对话：\n" + transcript)

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	out, err := llm.CompleteText(ctx, fast, llm.Request{
		System:      summarizePrompt,
		Messages:    []llm.Message{llm.TextMessage(llm.RoleUser, body.String())},
		Temperature: 0.3,
		// 0 = 用辅助端点配置的输出上限。
		MaxTokens: 0,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func BuildRecentTranscript(msgs []*msgLike, maxRunes int) string {
	var sb strings.Builder
	for _, m := range msgs {
		role := "用户"
		if m.role == "assistant" {
			role = "贾维斯"
		}
		content := m.content
		if rs := []rune(content); len(rs) > 500 {
			content = string(rs[:500]) + "…"
		}
		sb.WriteString(role + "：" + content + "\n")
	}
	out := sb.String()
	if rs := []rune(out); len(rs) > maxRunes {
		out = string(rs[len(rs)-maxRunes:])
	}
	return out
}

type msgLike struct {
	role    string
	content string
}
