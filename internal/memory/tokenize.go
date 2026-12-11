package memory

import (
	"math"
	"strings"
	"unicode"
)

// 中英混排分词：
//   - 拉丁字母/数字连续段作为一个词，并做小写化；
//   - CJK 字符按「单字 + 相邻二元组」切开（未引入词典，二元组召回已足够且零依赖）。
//
// 这一策略在中文短文本检索上明显优于纯字级或纯空格切分，
// 因为二元组近似捕捉了双音节词的边界。

func Tokenize(s string) []string {
	s = strings.ToLower(s)
	var tokens []string
	var latin strings.Builder
	var cjk []rune

	flushLatin := func() {
		if latin.Len() > 0 {
			w := latin.String()
			if len([]rune(w)) > 1 || !isStopword(w) {
				tokens = append(tokens, w)
			}
			latin.Reset()
		}
	}
	flushCJK := func() {
		if len(cjk) == 0 {
			return
		}
		for _, r := range cjk {
			if !isStopword(string(r)) {
				tokens = append(tokens, string(r))
			}
		}
		for i := 0; i+1 < len(cjk); i++ {
			bigram := string(cjk[i : i+2])
			if !isStopword(bigram) {
				tokens = append(tokens, bigram)
			}
		}
		cjk = cjk[:0]
	}

	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
			unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r):
			flushLatin()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			flushCJK()
			latin.WriteRune(r)
		default:
			flushLatin()
			flushCJK()
		}
	}
	flushLatin()
	flushCJK()
	return tokens
}

// 极短的高频虚词，去掉后能显著提升 BM25 的信噪比。
var stopwords = map[string]bool{
	"的": true, "了": true, "是": true, "在": true, "我": true, "你": true,
	"他": true, "她": true, "它": true, "们": true, "和": true, "与": true,
	"就": true, "都": true, "也": true, "很": true, "有": true, "会": true,
	"不": true, "这": true, "那": true, "个": true, "上": true, "下": true,
	"the": true, "a": true, "an": true, "is": true, "are": true, "of": true,
	"to": true, "and": true, "in": true, "it": true, "i": true, "you": true,
	"that": true, "this": true, "for": true, "on": true, "with": true,
}

func isStopword(s string) bool { return stopwords[s] }

func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

// isCJKPunct 把 CJK 标点当作硬分隔符，避免实体跨子句。
func isCJKPunct(r rune) bool {
	switch r {
	case '，', '。', '！', '？', '；', '：', '、', '（', '）', '【', '】',
		'《', '》', '「', '」', '『', '』', '“', '”', '‘', '’', '—', '…', '·', '～':
		return true
	}
	return false
}

// TokenWeight 给检索词加权：多字词/二元组承载精度，单字只提供召回。
// 不加权时，中文单字（如「叫」「名」）的 IDF 会被高估，
// 导致语义不相关的记忆被错误排到前面。
func TokenWeight(tok string) float64 {
	if len([]rune(tok)) <= 1 {
		return 0.3
	}
	return 1.0
}

// ExtractEntities 用规则抽取实体：英文专有名词、引号内容、CJK 中的
// 「大写字/连续 2-6 个汉字」候选，再过滤虚词。
// 规则抽取是图的廉价先验，模型抽取作为补充（见 agent 包）。
func ExtractEntities(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		n := len([]rune(s))
		if n < 2 || n > 24 {
			return
		}
		key := strings.ToLower(s)
		if seen[key] || isStopword(key) {
			return
		}
		// 含分隔符的多半是误抽的句子片段，不是实体
		if strings.ContainsAny(s, "，。！？；：、,.;:!?\n\t") {
			return
		}
		seen[key] = true
		out = append(out, s)
	}

	// 《》「」"" () 内的内容天然是专名
	for _, pair := range [][2]string{{"《", "》"}, {"「", "」"}, {"“", "”"}, {"\"", "\""}, {"（", "）"}, {"(", ")"}, {"【", "】"}} {
		parts := strings.Split(text, pair[0])
		for i := 1; i < len(parts); i++ {
			if idx := strings.Index(parts[i], pair[1]); idx > 0 {
				add(parts[i][:idx])
			}
		}
	}

	// 拉丁专名 / 技术名词
	var cur strings.Builder
	flush := func() {
		w := cur.String()
		cur.Reset()
		if len(w) < 2 {
			return
		}
		// 全大写缩写、驼峰、含数字/连字符，或首字母大写
		r := []rune(w)
		if strings.ToUpper(w) == w || unicode.IsUpper(r[0]) || strings.ContainsAny(w, "0123456789-_.") {
			add(w)
		}
	}
	for _, r := range text {
		// 关键：CJK 字符在 unicode 里也算 Letter，必须显式排除，
		// 否则整句中文会被拼成一个「实体」。
		if isCJK(r) || unicode.IsSpace(r) || isCJKPunct(r) {
			flush()
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// ---------------------------------------------------------------------------
// 内容词（content words）与虚词（function words）
// ---------------------------------------------------------------------------
//
// 中文没有空格，单字/二元组里混入了大量功能成分：「叫」「名」「是」「个」
// 这类字几乎出现在任何句子中，作为检索词毫无鉴别力。
// 把它们与真正的实词（「猫」「咖啡」「考研」）区别对待，是中文小额语料
// 检索质量的关键。
//
// 判定方式：查字频排名表。排名 < functionRankCutoff 的汉字视为功能字。
// 这等价于一个自动生成的、语料无关的中文停用词表——比手写列表稳得多。

const functionRankCutoff = 200

// IsFunctionChar 判断是否为高频功能字（无检索鉴别力）。
func IsFunctionChar(r rune) bool {
	if !isCJK(r) {
		return false
	}
	rank, ok := hanRank[r]
	return ok && rank < functionRankCutoff
}

// ContentTokens 只保留由实词成分构成的检索词（单字 + 二元组）。
// 用于计算"这一段内容到底有没有真正被提到"。
func ContentTokens(s string) []string {
	var out []string
	// 先按「实字连续段」切分，再在段内取单字与二元组。
	var run []rune
	flush := func() {
		for i, r := range run {
			out = append(out, string(r))
			if i+1 < len(run) {
				out = append(out, string(run[i:i+2]))
			}
		}
		run = run[:0]
	}
	for _, r := range s {
		if isCJK(r) {
			if IsFunctionChar(r) {
				flush()
				continue
			}
			run = append(run, r)
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue // 拉丁词由 Tokenize 负责
		}
		flush()
	}
	flush()
	// 拉丁词：长度 >= 3 或含大写/数字的视为内容词
	for _, t := range Tokenize(s) {
		rs := []rune(t)
		if len(rs) == 0 || isCJK(rs[0]) {
			continue
		}
		if len(rs) >= 3 || strings.ContainsAny(t, "0123456789-_") {
			out = append(out, t)
		}
	}
	return out
}

// ContentOverlap 返回 query 的内容词在 doc 中的**信息量加权**覆盖率（0~1）。
//
// 核心想法：权重用自信息（self-information / surprisal）
//
//	w = -log P(token)
//
// 而不是字长或固定值。一个词越罕见，命中它提供的证据量越大
// （Shannon 1948）。对「猫叫什么名字」这种查询，
// 命中「猫」（→3.0 bit）远比命中「叫」（→1.4 bit）更有说服力。
// 这自动解决了中文无词典分词的难题：不需要知道「猫」是名词，
// 只需知道它罕见。
func ContentOverlap(queryTokens []string, doc string) float64 {
	if len(queryTokens) == 0 {
		return 0
	}
	dl := strings.ToLower(doc)
	var total, hit float64
	seen := map[string]bool{}
	for _, t := range queryTokens {
		if seen[t] {
			continue
		}
		seen[t] = true
		p := termPriorDF(t)
		if p <= 0 {
			p = 0.01
		}
		// 自信息 + 字长微调：二元组比单字多一层组合约束。
		w := -math.Log(p) * (0.7 + 0.3*float64(len([]rune(t))))
		if w <= 0 {
			w = 0.01
		}
		total += w
		if strings.Contains(dl, t) {
			hit += w
		}
	}
	if total == 0 {
		return 0
	}
	return hit / total
}
