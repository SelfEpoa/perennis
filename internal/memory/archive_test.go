package memory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestArchiveRestoreIndexes(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	m, err := e.Remember(ctx, RememberInput{
		Content: "暑假一起去图书馆", Entities: []string{"Alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(n int) {
		t.Helper()
		if len(e.entityCandidates("alice")) != n || e.StatsCount() != n || len(e.vec) != n {
			t.Errorf("索引应各有 %d 条，实际实体 %d、文本 %d、向量 %d", n, len(e.entityCandidates("alice")), e.StatsCount(), len(e.vec))
		}
	}
	m.Archived = true
	if _, err := e.Update(ctx, m.ID, MemoryPatch{Archived: &m.Archived}); err != nil {
		t.Fatal(err)
	}
	check(0)
	// 重启后，已归档的记录不会被加载到任何活跃索引。
	e, err = NewEngine(e.db, nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	m.Archived = false
	if _, err := e.Update(ctx, m.ID, MemoryPatch{Archived: &m.Archived}); err != nil {
		t.Fatal(err)
	}
	check(1)
	if err := e.Delete(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestEditReplacesDerivedSearchData(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	m, err := e.Remember(ctx, RememberInput{Content: "旧内容", Summary: "旧摘要", Entities: []string{"旧项目"}})
	if err != nil {
		t.Fatal(err)
	}
	text := "参加「新项目」的评审"
	updated, err := e.Update(ctx, m.ID, MemoryPatch{Content: &text})
	if err != nil || updated == nil {
		t.Fatalf("修改失败: %v", err)
	}
	if updated.Summary != "" || len(e.bm25.Search("旧摘要", 5)) != 0 || len(e.entityCandidates("旧项目")) != 0 {
		t.Fatalf("旧摘要或实体仍在索引中: %+v", updated)
	}
	if hits := e.entityCandidates("新项目"); len(hits) != 1 || hits[0].ID != m.ID {
		t.Fatalf("应该按新实体找到更新后的记录: %+v", hits)
	}
}

func TestArchiveBackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	src := newTestEngine(t)
	m, err := src.Remember(ctx, RememberInput{
		Kind: KindGoal, Content: "周末骑车去山顶", Summary: "周末计划", Entities: []string{"周末出行"},
	})
	if err != nil {
		t.Fatal(err)
	}
	m.Archived = true
	if _, err := src.Update(ctx, m.ID, MemoryPatch{Archived: &m.Archived}); err != nil {
		t.Fatal(err)
	}
	backup, err := src.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(backup)
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(data, &items); err != nil {
		t.Fatal(err)
	}
	dst := newTestEngine(t)
	for _, want := range []int{1, 0} {
		if n, err := dst.Import(ctx, items); err != nil || n != want {
			t.Fatalf("预计导入 %d 条，实际 %d 条: %v", want, n, err)
		}
	}
	got, count, err := dst.List(ctx, nil, true, 20, 0)
	if err != nil || count != 1 || len(got) != 1 || !got[0].Archived || dst.StatsCount() != 0 {
		t.Fatalf("导入后应该只有一条已归档的记忆: %v, %d, %v", got, count, err)
	}
	got[0].Archived = false
	if _, err := dst.Update(ctx, got[0].ID, MemoryPatch{Archived: &got[0].Archived}); err != nil {
		t.Fatal(err)
	}
	if got[0].Summary != m.Summary || len(dst.entityCandidates("周末出行")) != 1 || len(dst.vec) != 1 {
		t.Fatal("恢复后缺少摘要、实体或向量")
	}
}

func TestImportPreservesDistinctIDs(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	items := []map[string]any{
		{"id": "e395ad43-6d6b-40a3-83af-477145197591", "content": "学习摄影", "kind": "goal", "pinned": true},
		{"id": "0c9b15ed-9bdb-4e7b-aff1-7dd3ed4f8d86", "content": "学习摄影", "kind": "episodic"},
	}
	if n, err := e.Import(ctx, items); err != nil || n != 2 || e.StatsCount() != 2 {
		t.Fatalf("备份中不同 id 的记忆不应按相似度合并: %d, %v", n, err)
	}
	if n, err := e.Import(ctx, items); err != nil || n != 0 {
		t.Fatalf("重复导入应跳过已有记录: %d, %v", n, err)
	}
	m, err := e.Get(ctx, items[0]["id"].(string))
	if err != nil || m == nil || m.Kind != KindGoal || !m.Pinned || m.AccessCount != 0 {
		t.Fatalf("重复导入不应修改原始记忆: %+v, %v", m, err)
	}
}

func TestMergeMemoriesAtomic(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t)
	var group []*Memory
	for _, name := range []string{"Alice", "Bob"} {
		m, err := e.Remember(ctx, RememberInput{Content: name, Entities: []string{name}})
		if err != nil {
			t.Fatal(err)
		}
		group = append(group, m)
	}
	// 模拟用户在模型生成合并计划的过程中置顶了第二条。
	pin := true
	if _, err := e.Update(ctx, group[1].ID, MemoryPatch{Pinned: &pin}); err != nil {
		t.Fatal(err)
	}
	if err := e.mergeMemories(ctx, group); err != nil || e.StatsCount() != 2 {
		t.Fatalf("不应执行过期的合并计划: %v", err)
	}
	pin = false
	current, err := e.Update(ctx, group[1].ID, MemoryPatch{Pinned: &pin})
	if err != nil {
		t.Fatal(err)
	}
	group[1] = current
	if _, err := e.db.SQL().Exec(`CREATE TRIGGER fail_archive BEFORE UPDATE OF archived ON memories
		BEGIN SELECT RAISE(ABORT, 'archive failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := e.mergeMemories(ctx, group); err == nil {
		t.Fatal("归档失败时应返回错误")
	}
	first, err := e.Get(ctx, group[0].ID)
	if err != nil || first.Content != "Alice" || e.StatsCount() != 2 {
		t.Fatalf("合并失败后数据库和索引应保持原样: %+v, %v", first, err)
	}
	if _, err := e.db.SQL().Exec("DROP TRIGGER fail_archive"); err != nil {
		t.Fatal(err)
	}
	if err := e.mergeMemories(ctx, group); err != nil {
		t.Fatal(err)
	}
	first, err = e.Get(ctx, group[0].ID)
	hits := e.entityCandidates("Bob")
	if err != nil || !strings.Contains(first.Content, "Bob") || len(hits) != 1 || hits[0].ID != first.ID || e.StatsCount() != 1 {
		t.Fatalf("合并后应通过第二条的实体找到保留项: %+v, %+v, %v", first, hits, err)
	}
}
