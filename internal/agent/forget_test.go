package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/jarvis-agent/jarvis/internal/memory"
)

func TestForgetRequiresUniqueMatch(t *testing.T) {
	ctx := context.Background()
	a, _, _ := newTestAgent(t, nil)
	forget := findTool(t, a.tools, "forget")
	recall := findTool(t, a.tools, "recall")
	first, err := a.mem.Remember(ctx, memory.RememberInput{Content: "杭州项目将在周五上线"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.mem.Remember(ctx, memory.RememberInput{Content: "成都项目需要补充文档"})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", "  ", "zzzunrelated", "项目", "%", "_"} {
		_, _ = forget.Run(ctx, schema(map[string]string{"query": q}))
		if a.mem.StatsCount() != 2 {
			t.Fatalf("查询 %q 不应归档任何记忆", q)
		}
	}
	got, err := recall.Run(ctx, schema(map[string]string{"query": "杭州项目"}))
	if err != nil || !strings.Contains(got, first.ID) {
		t.Fatalf("检索应返回可用于精确归档的 id: %q, %v", got, err)
	}
	for _, args := range []map[string]string{{"query": " 杭州项目 "}, {"id": second.ID}} {
		if result, err := forget.Run(ctx, schema(args)); err != nil || !strings.Contains(result, "已归档") {
			t.Fatalf("归档 %v 失败: %q, %v", args, result, err)
		}
	}
	if a.mem.StatsCount() != 0 {
		t.Fatal("已归档的记忆仍在检索索引中")
	}
}

func TestConsolidateProtectsPinnedMemories(t *testing.T) {
	ctx := context.Background()
	var plan memory.ConsolidateResult
	a, _, _ := newTestAgent(t, func(map[string]any) string { return string(schema(plan)) })
	var items []*memory.Memory
	for i, text := range []string{"想去青岛度假", "每周六学钢琴", "工作用 Go", "喜欢清淡的食物"} {
		m, err := a.mem.Remember(ctx, memory.RememberInput{Content: text, Pinned: i < 2})
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, m)
	}
	plan.MergeIDs = [][]string{{items[2].ID, items[0].ID}}
	plan.ForgetIDs = []string{items[1].ID, items[3].ID}
	if _, err := a.mem.Consolidate(ctx, a.fast, "", ""); err != nil {
		t.Fatal(err)
	}
	for i, m := range items {
		got, err := a.mem.Get(ctx, m.ID)
		if err != nil || got == nil || got.Archived != (i == 3) || got.Content != m.Content {
			t.Errorf("意外的合并或归档: %+v, %v", got, err)
		}
	}
	if n := a.mem.StatsCount(); n != 3 {
		t.Errorf("应保留 3 条活跃索引，得到 %d", n)
	}
}
