package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/memory"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// ToolDeps 是工具可以访问的能力集合。
type ToolDeps struct {
	Mem     *memory.Engine
	DB      *store.DB
	Session string
	// UploadsDir 是本服务对浏览器暴露的文件目录（<data_dir>/uploads）。
	// 主动分享的资源会落到这里，因为浏览器只能访问这个目录下的文件。
	UploadsDir string
	// DataDir 是数据目录；bash 的完整输出（截断时）落在这里的 bash-out/。
	DataDir string
}

// ToolImpl 是可执行工具的完整定义。
type ToolImpl struct {
	Def llm.Tool
	Run func(ctx context.Context, args json.RawMessage) (string, error)
	// Attach 用于「模态工具」：成功时返回一个媒体块（注入上下文，且不向模型返回任何文本），
	// 失败时返回一段说明文本（作为普通工具结果返回，不注入媒体，也不报错）。
	//
	// 两个返回值的含义：(block, failureText)。block 非 nil 表示成功。
	Attach func(ctx context.Context, args json.RawMessage) (*llm.Block, string)
	// Share 是 Attach 的反方向：不是把用户给的东西读进来，而是把贾维斯自己找到的
	// 东西（一张图、一段音频、一个网页、一个文件）交给用户看。
	// 成功后返回一份可展示的资源，前端渲染成卡片；失败返回说明文本（同样不报错）。
	Share func(ctx context.Context, args json.RawMessage) (*store.Share, string)
}

func schema(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// BuildTools 返回本轮可用的工具列表。
//
// toolsCfg.EnableBash 打开命令执行；cfg.Chat.Modalities 决定注册哪些模态工具。
func BuildTools(d ToolDeps, toolsCfg config.ToolsConfig, modalities []string) []ToolImpl {
	tools := []ToolImpl{
		{
			Def: llm.Tool{
				Name: "recall",
				Description: "在长期记忆里做一次主动检索。当你隐约觉得有相关的事但当前上下文没给出时用它。" +
					"参数 query 是自然语言描述（例如「上次说的那个项目卡在哪」）。返回匹配的记忆条目。",
				Schema: schema(map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "description": "要检索的内容，自然语言"},
						"k":     map[string]any{"type": "integer", "description": "返回条数，默认 6", "minimum": 1, "maximum": 20},
					},
					"required": []string{"query"},
				}),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var a struct {
					Query string `json:"query"`
					K     int    `json:"k"`
				}
				if err := json.Unmarshal(args, &a); err != nil {
					return "", fmt.Errorf("参数解析失败: %w", err)
				}
				if a.K <= 0 {
					a.K = 6
				}
				mems, err := d.Mem.Retrieve(ctx, memory.Query{Text: a.Query, K: a.K, Touch: true})
				if err != nil {
					return "", err
				}
				if len(mems) == 0 {
					return "长期记忆里没有找到相关的内容。", nil
				}
				var sb strings.Builder
				for _, m := range mems {
					sb.WriteString(fmt.Sprintf("- [%s | 重要度%.2f | %s] %s\n",
						m.Kind, m.Importance, time.Unix(m.CreatedAt, 0).Format("2006-01-02"), m.Content))
				}
				return sb.String(), nil
			},
		},
		{
			Def: llm.Tool{
				Name: "remember",
				Description: "把一件重要的事写进永久记忆。只在「这件事以后一定用得上」时调用，" +
					"例如对方定下的目标、一条硬性偏好、一个承诺。不要用来记录闲聊。",
				Schema: schema(map[string]any{
					"type": "object",
					"properties": map[string]any{
						"content":    map[string]any{"type": "string", "description": "以第三人称写的完整陈述句，未来能独立看懂"},
						"kind":       map[string]any{"type": "string", "enum": []string{"episodic", "semantic", "procedural", "reflection", "identity", "goal"}},
						"importance": map[string]any{"type": "number", "minimum": 0, "maximum": 1, "description": "0~1，未来有多重要"},
					},
					"required": []string{"content"},
				}),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var a struct {
					Content    string  `json:"content"`
					Kind       string  `json:"kind"`
					Importance float64 `json:"importance"`
				}
				if err := json.Unmarshal(args, &a); err != nil {
					return "", fmt.Errorf("参数解析失败: %w", err)
				}
				kind := memory.Kind(a.Kind)
				if !kind.Valid() {
					kind = memory.KindSemantic
				}
				m, err := d.Mem.Remember(ctx, memory.RememberInput{
					Kind: kind, Content: a.Content, Importance: a.Importance,
					Subject: "user", Source: "tool", SessionID: d.Session,
				})
				if err != nil {
					return "", err
				}
				return "已记住（id=" + m.ID + "）：" + m.Content, nil
			},
		},
		{
			Def: llm.Tool{
				Name:        "forget",
				Description: "归档一条已经过时或错误的记忆（软删除，可恢复）。参数是记忆的 id 或一句能唯一定位它的描述。",
				Schema: schema(map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":    map[string]any{"type": "string", "description": "记忆 id；若不确定，用 query 检索"},
						"query": map[string]any{"type": "string", "description": "用描述定位要遗忘的记忆"},
					},
				}),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var a struct {
					ID    string `json:"id"`
					Query string `json:"query"`
				}
				if err := json.Unmarshal(args, &a); err != nil {
					return "", fmt.Errorf("参数解析失败: %w", err)
				}
				id := a.ID
				if id == "" && a.Query != "" {
					mems, err := d.Mem.Retrieve(ctx, memory.Query{Text: a.Query, K: 1})
					if err != nil {
						return "", err
					}
					if len(mems) == 0 {
						return "没有找到匹配的记忆。", nil
					}
					id = mems[0].ID
				}
				if id == "" {
					return "", fmt.Errorf("需要 id 或 query")
				}
				m, err := d.Mem.Get(ctx, id)
				if err != nil || m == nil {
					return "找不到这条记忆。", nil
				}
				if m.Pinned {
					return "这条记忆被置顶了，不能自动遗忘。", nil
				}
				m.Archived = true
				if err := d.Mem.Update(ctx, m); err != nil {
					return "", err
				}
				return "已归档：" + m.Content, nil
			},
		},
		{
			Def: llm.Tool{
				Name:        "now",
				Description: "获取当前精确时间、时区与距离上次对话的间隔。当涉及「今天/明天/多久没见」时必须先调用。",
				Schema:      schema(map[string]any{"type": "object", "properties": map[string]any{}}),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				now := time.Now()
				out := "现在：" + now.Format("2006-01-02 15:04:05 Monday") + "（" + now.Location().String() + "）\n"
				out += "距离 1970 年：" + fmt.Sprint(now.Unix()) + " 秒\n"
				var last int64
				row := d.DB.SQL().QueryRowContext(ctx,
					`SELECT COALESCE(MAX(created_at),0) FROM messages WHERE role = 'user' AND created_at < ?`, now.Unix())
				_ = row.Scan(&last)
				if last > 0 {
					gap := time.Duration(now.Unix()-last) * time.Second
					out += "距离用户上一条消息：" + humanDuration(gap) + "\n"
				}
				return out, nil
			},
		},
		{
			Def: llm.Tool{
				Name: "calculate",
				Description: "精确计算数学表达式（+ - * / % ^、括号、sqrt/log/abs/round/floor/ceil、min/max）。" +
					"数字计算必须用它，不要心算。",
				Schema: schema(map[string]any{
					"type": "object",
					"properties": map[string]any{
						"expression": map[string]any{"type": "string", "description": "例如 (120*1.08)^2"},
					},
					"required": []string{"expression"},
				}),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				var a struct {
					Expression string `json:"expression"`
				}
				if err := json.Unmarshal(args, &a); err != nil {
					return "", fmt.Errorf("参数解析失败: %w", err)
				}
				v, err := evalExpr(a.Expression)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("%s = %s", a.Expression, trimFloat(v)), nil
			},
		},
		{
			Def: llm.Tool{
				Name: "fetch",
				Description: "抓取一个公开网页的正文纯文本（自动去掉 HTML 标签）。" +
					"用于核查事实、读取文档、跟进链接。只支持 http/https。",
				Schema: schema(map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url":       map[string]any{"type": "string", "description": "完整 URL"},
						"max_chars": map[string]any{"type": "integer", "description": "最多返回多少字符，默认 4000"},
					},
					"required": []string{"url"},
				}),
			},
			Run: fetchTool,
		},
		{
			Def: llm.Tool{
				Name:        "memory_stats",
				Description: "查看自己的记忆库规模与构成。当对方问「你记得我什么」时，先看这个再精确检索。",
				Schema:      schema(map[string]any{"type": "object", "properties": map[string]any{}}),
			},
			Run: func(ctx context.Context, args json.RawMessage) (string, error) {
				s, err := d.Mem.Stats(ctx)
				if err != nil {
					return "", err
				}
				kinds := make([]string, 0, len(s.ByKind))
				for k, v := range s.ByKind {
					kinds = append(kinds, fmt.Sprintf("%s=%d", k, v))
				}
				sort.Strings(kinds)
				return fmt.Sprintf("记忆总数 %d（已归档 %d），实体 %d，关系三元组 %d，记忆间链接 %d\n构成：%s",
					s.Total, s.Archived, s.Entities, s.Edges, s.Links, strings.Join(kinds, "，")), nil
			},
		},
	}

	// 模态工具与 bash：按用户配置注册。
	tools = append(tools, buildMediaTools(modalities)...)
	// 分享是反方向的能力，不依赖模型自身模态——只要能找到资源就能分享。
	tools = append(tools, shareTool(d.UploadsDir))
	if toolsCfg.EnableBash {
		tools = append(tools, bashTool(toolsCfg, d.DataDir))
	}
	return tools
}

func humanDuration(d time.Duration) string {
	if d < time.Minute {
		return "不到一分钟"
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%d 小时 %d 分钟", int(d.Hours()), int(d.Minutes())%60)
	}
	days := int(d.Hours() / 24)
	if days == 1 {
		return "1 天"
	}
	return fmt.Sprintf("%d 天", days)
}

func trimFloat(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "无效结果"
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return fmt.Sprintf("%.0f", v)
	}
	s := fmt.Sprintf("%.10f", v)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return s
}

// ---------- 表达式求值（递归下降） ----------

func evalExpr(s string) (float64, error) {
	p := &parser{src: []rune(strings.TrimSpace(s))}
	v, err := p.parseExpr()
	if err != nil {
		return 0, err
	}
	p.skipSpace()
	if p.pos < len(p.src) {
		return 0, fmt.Errorf("表达式在位置 %d 处有多余字符: %q", p.pos, string(p.src[p.pos:]))
	}
	return v, nil
}

type parser struct {
	src []rune
	pos int
}

func (p *parser) skipSpace() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *parser) peek() rune {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *parser) parseExpr() (float64, error) { return p.parseAdd() }

func (p *parser) parseAdd() (float64, error) {
	left, err := p.parseMul()
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek() {
		case '+':
			p.pos++
			r, err := p.parseMul()
			if err != nil {
				return 0, err
			}
			left += r
		case '-':
			p.pos++
			r, err := p.parseMul()
			if err != nil {
				return 0, err
			}
			left -= r
		default:
			return left, nil
		}
	}
}

func (p *parser) parseMul() (float64, error) {
	left, err := p.parsePow()
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek() {
		case '*':
			p.pos++
			r, err := p.parsePow()
			if err != nil {
				return 0, err
			}
			left *= r
		case '/':
			p.pos++
			r, err := p.parsePow()
			if err != nil {
				return 0, err
			}
			if r == 0 {
				return 0, fmt.Errorf("除数为零")
			}
			left /= r
		case '%':
			p.pos++
			r, err := p.parsePow()
			if err != nil {
				return 0, err
			}
			if r == 0 {
				return 0, fmt.Errorf("取模为零")
			}
			left = math.Mod(left, r)
		default:
			return left, nil
		}
	}
}

func (p *parser) parsePow() (float64, error) {
	base, err := p.parseUnary()
	if err != nil {
		return 0, err
	}
	if p.peek() == '^' {
		p.pos++
		exp, err := p.parsePow() // 右结合
		if err != nil {
			return 0, err
		}
		return math.Pow(base, exp), nil
	}
	return base, nil
}

func (p *parser) parseUnary() (float64, error) {
	switch p.peek() {
	case '-':
		p.pos++
		v, err := p.parseUnary()
		return -v, err
	case '+':
		p.pos++
		return p.parseUnary()
	}
	return p.parsePrimary()
}

func (p *parser) parsePrimary() (float64, error) {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0, fmt.Errorf("表达式意外结束")
	}
	if p.src[p.pos] == '(' {
		p.pos++
		v, err := p.parseExpr()
		if err != nil {
			return 0, err
		}
		if p.peek() != ')' {
			return 0, fmt.Errorf("缺少右括号")
		}
		p.pos++
		return v, nil
	}
	// 函数
	start := p.pos
	for p.pos < len(p.src) && (isAlpha(p.src[p.pos])) {
		p.pos++
	}
	if p.pos > start {
		name := string(p.src[start:p.pos])
		if p.peek() != '(' {
			return 0, fmt.Errorf("未知标识符 %q", name)
		}
		p.pos++ // '('
		var args []float64
		if p.peek() != ')' {
			for {
				v, err := p.parseExpr()
				if err != nil {
					return 0, err
				}
				args = append(args, v)
				if p.peek() == ',' {
					p.pos++
					continue
				}
				break
			}
		}
		if p.peek() != ')' {
			return 0, fmt.Errorf("函数 %s 缺少右括号", name)
		}
		p.pos++
		return applyFunc(name, args)
	}
	// 数字
	numStart := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if (c >= '0' && c <= '9') || c == '.' || c == 'e' || c == 'E' ||
			((c == '+' || c == '-') && p.pos > numStart && (p.src[p.pos-1] == 'e' || p.src[p.pos-1] == 'E')) {
			p.pos++
			continue
		}
		break
	}
	if p.pos == numStart {
		return 0, fmt.Errorf("位置 %d 处无法解析：%q", p.pos, string(p.src[p.pos]))
	}
	var v float64
	if _, err := fmt.Sscanf(string(p.src[numStart:p.pos]), "%g", &v); err != nil {
		return 0, fmt.Errorf("非法数字 %q", string(p.src[numStart:p.pos]))
	}
	return v, nil
}

func isAlpha(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
}

func applyFunc(name string, args []float64) (float64, error) {
	need := func(n int) error {
		if len(args) != n {
			return fmt.Errorf("%s 需要 %d 个参数，收到 %d", name, n, len(args))
		}
		return nil
	}
	switch strings.ToLower(name) {
	case "sqrt":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Sqrt(args[0]), nil
	case "log", "ln":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Log(args[0]), nil
	case "log10":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Log10(args[0]), nil
	case "abs":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Abs(args[0]), nil
	case "round":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Round(args[0]), nil
	case "floor":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Floor(args[0]), nil
	case "ceil":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Ceil(args[0]), nil
	case "sin":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Sin(args[0]), nil
	case "cos":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Cos(args[0]), nil
	case "tan":
		if err := need(1); err != nil {
			return 0, err
		}
		return math.Tan(args[0]), nil
	case "min":
		if len(args) == 0 {
			return 0, fmt.Errorf("min 至少需要一个参数")
		}
		m := args[0]
		for _, v := range args[1:] {
			m = math.Min(m, v)
		}
		return m, nil
	case "max":
		if len(args) == 0 {
			return 0, fmt.Errorf("max 至少需要一个参数")
		}
		m := args[0]
		for _, v := range args[1:] {
			m = math.Max(m, v)
		}
		return m, nil
	}
	return 0, fmt.Errorf("不支持的函数 %q", name)
}
