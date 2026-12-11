package store

import (
	"context"
	"strings"
)

// 推理文本归一化 + 一次性历史数据修复。
//
// 背景：模型流式下发的 reasoning_content 是**逐 token** 的，换行也按 token 边界出现，
// 于是同一句话会被切成
//
//	工具：recall, remember, forget, now, calculate, fetch
//	, memory_stats
//	。
//
// 这种断行不是作者的分段意图。早期版本更糟：把每个字符增量当成独立条目落库，
// 一段推理变成几十行碎词——实时界面看的是不断拼接的字符串所以正常，
// 只有刷新之后才暴露成竖排列表。
const repairThoughtFragmentsKey = "repair_thought_fragments_v6"

// 句子终结符：出现在**行尾**说明这句话讲完了，下一行可以另起一段。
const sentenceEnd = "。！？…；：.!?;:」』”\"）)"

// 续行起始符：出现在**行首**说明这是上一句的延续（标点不能打头）。
const continuationStart = "，,。、；：！？）》」』”\"—-…·"

// JoinThoughtFragments 把 token 边界造成的断行粘回句子。
//
// 判据是「这句话讲完了吗」而不是行长：
//   - 行尾没有句子终结符 → 下一行必然是同句延续，合并；
//   - 下一行以标点开头 → 必然是延续（标点不可能打头），合并；
//   - 否则视为作者真正的分段，保留。
//
// 空行是硬分段，永远不跨过；带 [stage] 前缀的行是另一套结构，原样保留。
func JoinThoughtFragments(thought string) string {
	if thought == "" {
		return ""
	}

	var out []string
	merged := false
	hardBreak := true // 开头视为硬分段
	for _, line := range strings.Split(thought, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			hardBreak = true
			continue
		}
		// [stage] 行自成一条，不参与粘合
		if strings.HasPrefix(trimmed, "[") {
			out = append(out, trimmed)
			hardBreak = true
			continue
		}
		if hardBreak || len(out) == 0 || strings.HasPrefix(out[len(out)-1], "[") {
			out = append(out, trimmed)
			hardBreak = false
			continue
		}

		prev := out[len(out)-1]
		if !endsSentence(prev) || startsWithContinuation(trimmed) {
			out[len(out)-1] = prev + joinSeparator(prev, line, trimmed) + trimmed
			merged = true
			continue
		}
		out = append(out, trimmed)
	}
	if !merged {
		return thought
	}
	return strings.Join(out, "\n")
}

// joinSeparator 决定粘合两行时中间要不要加空格。
//
// 流式 delta 在**单词边界**断行时，空格会留在某一边（通常是下一行的行首）：
//
//	"...from"/" context it's..."  → 应得到 "from context"
//
// 而**单词内部**被切开时两边都没有空格：
//
//	"a bit need"/"led. I should..."  → 应得到 "needed"
//
// 所以判据只有一条：原始行有没有前导空格。
// 早期版本靠「两边都是字母」猜空格，会把 need+led 粘成 "need led"，反而错。
func joinSeparator(prev, rawLine, trimmed string) string {
	if strings.HasPrefix(rawLine, " ") {
		return " "
	}
	return ""
}

// 收尾字符：它们在句末时不属于句子本体，判断前要先剥掉。
// 否则 `evening ("` 这种被截在引号处的行会被误判成「讲完了」。
const closingChars = "\"'”’）)】」』>"

// reorderLegacyThought 修正旧版落库格式的时间线错位。
//
// 旧版把模型原生推理存在单独的数组里，落库时拼在最前面，于是库里变成
// 「推理 → 体会 → 回想 → 完成」，而实际发生顺序是「体会 → 回想 → 推理」。
// 旧格式无法精确还原交替时刻，但可以确定：推理发生在本轮内心独白之后、
// 工具调用与结束标记之前。所以把这块无标签文本挮到第一个 [tool]/[done] 前。
//
// 新格式不再有此特征（推理带 [reasoning] 前缀，且出现在真实位置），
// 因此这个函数对新数据是空操作，可以重入。
func reorderLegacyThought(thought string) string {
	lines := strings.Split(thought, "\n")
	lead := 0
	for lead < len(lines) && strings.TrimSpace(lines[lead]) == "" {
		lead++
	}
	// 首个非空行就带 [stage] → 新格式或已被修正过，不动。
	if lead >= len(lines) || strings.HasPrefix(strings.TrimSpace(lines[lead]), "[") {
		return thought
	}
	headEnd := lead
	for headEnd < len(lines) {
		t := strings.TrimSpace(lines[headEnd])
		if strings.HasPrefix(t, "[") {
			break
		}
		headEnd++
	}
	closing := -1
	for k := headEnd; k < len(lines); k++ {
		t := strings.TrimSpace(lines[k])
		if strings.HasPrefix(t, "[tool]") || strings.HasPrefix(t, "[done]") {
			closing = k
			break
		}
	}
	if closing < 0 {
		// 没有工具 / 结束标记（更早的版本不写 [done]，或本轮直接回答）。
		// 只有「剩余行全是 stage 行」才能断定推理排在它们之后；
		// 否则无法判定位置，保持原样。
		for k := headEnd; k < len(lines); k++ {
			if t := strings.TrimSpace(lines[k]); t != "" && !strings.HasPrefix(t, "[") {
				return thought
			}
		}
		closing = len(lines)
	}
	head := lines[lead:headEnd]
	var out []string
	out = append(out, lines[:lead]...)
	out = append(out, lines[headEnd:closing]...)
	// 补上 [reasoning] 前缀。旧格式里这块无标签文本就是模型原生推理，
	// 不加前缀的话前端会把它当成上一条 stage（通常是 [recall]）的续行。
	out = append(out, "[reasoning] "+strings.Join(head, "\n"))
	out = append(out, lines[closing:]...)
	return strings.Join(out, "\n")
}

func endsSentence(s string) bool {
	r := []rune(strings.TrimRight(s, " \t"))
	// 先剥掉尾部的引号 / 右括号：`。”` 算讲完（前面是句号），
	// 而 `("` 不算（前面是左括号，话没说完）。
	for len(r) > 0 && strings.ContainsRune(closingChars, r[len(r)-1]) {
		r = r[:len(r)-1]
	}
	if len(r) == 0 {
		return false
	}
	return strings.ContainsRune(sentenceEnd, r[len(r)-1])
}

func startsWithContinuation(s string) bool {
	r := []rune(s)
	if len(r) == 0 {
		return false
	}
	return strings.ContainsRune(continuationStart, r[0])
}

// RepairThoughtFragments 对全库做一次幂等的推理文本修复，返回改写行数。
//
// 做两件事：
//  1. 把 token 边界造成的断行粘回句子（JoinThoughtFragments）；
//  2. 把旧版排错顺序的推理块摆回它真实的时刻（reorderLegacyThought）。
func (d *DB) RepairThoughtFragments(ctx context.Context) (int, error) {
	if v, ok, err := d.GetKV(ctx, repairThoughtFragmentsKey); err != nil {
		return 0, err
	} else if ok && v == "done" {
		return 0, nil
	}

	rows, err := d.sql.QueryContext(ctx, `SELECT id, thought FROM messages WHERE thought <> ''`)
	if err != nil {
		return 0, err
	}
	type item struct{ id, thought string }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.thought); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	fixed := 0
	for _, it := range items {
		next := reorderLegacyThought(JoinThoughtFragments(it.thought))
		if next == it.thought {
			continue
		}
		if _, err := d.sql.ExecContext(ctx,
			`UPDATE messages SET thought = ? WHERE id = ?`, next, it.id); err != nil {
			return fixed, err
		}
		fixed++
	}
	if err := d.SetKV(ctx, repairThoughtFragmentsKey, "done"); err != nil {
		return fixed, err
	}
	return fixed, nil
}
