package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// 逐 token 落库留下的真实形态：一段中文被切成十几个碎片。
const fragmentedThought = `用户
问我
有哪些 function
 calling。我可以直接
列出
工具清单
。不需要
调用
工具。刚才
已经
大致
说了
[appraisal] 他在确认我到底能做什么，不是闲聊。
[recall] 想起了 2 件事。`

func TestJoinThoughtFragments(t *testing.T) {
	got := JoinThoughtFragments(fragmentedThought)
	// 碎片必须粘回一整句
	if !strings.Contains(got, "用户问我有哪些 function calling。我可以直接列出工具清单。不需要调用工具。刚才已经大致说了") {
		t.Errorf("碎片未正确粘合:\n%s", got)
	}
	// 带 [stage] 的行必须原样保留，不能被并进正文
	for _, want := range []string{"[appraisal] 他在确认我到底能做什么，不是闲聊。", "[recall] 想起了 2 件事。"} {
		if !strings.Contains(got, want) {
			t.Errorf("stage 行丢失: %q\n实际:\n%s", want, got)
		}
	}
	// 粘合后行数应显著减少
	if n := len(strings.Split(got, "\n")); n > 4 {
		t.Errorf("粘合后仍有 %d 行:\n%s", n, got)
	}

	// token 边界断行（行尾无句末标点 / 下以标点开头）也必须粘回
	for _, frag := range []string{"fetch, memory_stats", "memory_stats。"} {
		if strings.Contains(got, "\n"+frag) || strings.Contains(got, frag+"\n") {
			t.Errorf("token 边界断行未粘合: %q\n实际:\n%s", frag, got)
		}
	}
}

func TestJoinThoughtFragmentsLeavesNormalTextAlone(t *testing.T) {
	// 正常的长句推理（每行都 >= 阈值）不能被改动
	normal := "用户问我有哪些函数可以调用。\n他大概是在确认边界，不是闲聊。\n[appraisal] 想确认能力范围。"
	if got := JoinThoughtFragments(normal); got != normal {
		t.Errorf("正常文本被改动了:\nwant %q\ngot  %q", normal, got)
	}
}

func TestJoinThoughtFragmentsPreservesEnglishSpacing(t *testing.T) {
	// 英文 token 边界带前导空格，粘合后不能变成 "用户问我有哪些function calling。"
	got := JoinThoughtFragments("有哪些 function\n calling。我可以直接")
	if !strings.Contains(got, "function calling") {
		t.Errorf("英文单词被粘在一起: %q", got)
	}
}

func TestRepairThoughtFragmentsIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	sess, err := db.CreateSession(ctx, "测试")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AppendMessage(ctx, &Message{
		SessionID: sess.ID, Role: "assistant", Content: "好。", Thought: fragmentedThought,
	}); err != nil {
		t.Fatal(err)
	}

	// Open() 启动时已经跑过一次修复（当时库里还没数据），标记已置位。
	// 清掉标记，模拟「升级前就存在脏数据」的真实场景。
	if err := db.SetKV(ctx, repairThoughtFragmentsKey, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM kv WHERE k = ?`, repairThoughtFragmentsKey); err != nil {
		t.Fatal(err)
	}
	// 第一次修复：应改动 1 行
	n, err := db.RepairThoughtFragments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("应修复 1 行，实际 %d", n)
	}
	msgs, err := db.Messages(ctx, sess.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msgs[0].Thought, "用户问我有哪些 function calling。我可以直接列出工具清单。") {
		t.Errorf("库里的 thought 未被修复:\n%s", msgs[0].Thought)
	}

	// 第二次：kv 标记应让它直接跳过
	n2, err := db.RepairThoughtFragments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n2 != 0 {
		t.Errorf("重复执行应跳过，实际又改了 %d 行", n2)
	}
}

func TestJoinThoughtFragmentsRejoinsEnglishTokens(t *testing.T) {
	// 英文推理被 token 边界切开时，行首的空格会丢失（"User" + "asks the time"）。
	// 直接相拼会得到 "Userasks the time"——中文看不出问题，英文里非常刺眼。
	// 早期版本只在原始行以空格开头时才补空格，靠不住。
	frag := "User\n asks the time. I know from\n context it's 06:57, but\n wait — earlier I said\n \"八点还算合适\". That's inconsistent.\n Actually the system says \n06:57 Friday morning. Hmm,\n but conversation felt like evening. Let\n me call now tool to be accurate."
	got := JoinThoughtFragments(frag)
	if strings.Contains(got, "Userasks") || strings.Contains(got, "fromcontext") || strings.Contains(got, "Letme") {
		t.Errorf("英文单词被粘在一起:\n%s", got)
	}
	// 引号结尾的行没讲完，必须并进上一句
	if !strings.Contains(got, `evening. Let me call now tool to be accurate.`) {
		t.Errorf("引号截断的行未正确粘合:\n%s", got)
	}
	// "inconsistent." 是句末，模型确实在这里分段，所以保留 2 段是对的。
	// 关键是每段自身必须粘干净。
	if n := len(strings.Split(got, "\n")); n != 2 {
		t.Errorf("应保留模型自己的 2 段，实际 %d 行:\n%s", n, got)
	}
}

func TestReorderLegacyThoughtWithoutDone(t *testing.T) {
	// 更早的版本不写 [done]：推理排在全部 stage 行之前时，应整体挮到末尾。
	legacy := "对方在倾诉，先接住情绪。\n不要长篇大论。\n" +
		"[appraisal] 正在体会这句话背后的东西…\n" +
		"[appraisal] （用规则快速判断）\n" +
		"[recall] 回想与之相关的事…"
	want := "[appraisal] 正在体会这句话背后的东西…\n" +
		"[appraisal] （用规则快速判断）\n" +
		"[recall] 回想与之相关的事…\n" +
		"[reasoning] 对方在倾诉，先接住情绪。\n不要长篇大论。"
	if got := reorderLegacyThought(legacy); got != want {
		t.Errorf("无 [done] 时时间线未修正:\nwant:\n%s\n\ngot:\n%s", want, got)
	}
}

func TestReorderLegacyThought(t *testing.T) {
	// 旧版把原生推理拼在最前，实际顺序是 体会 → 回想 → 推理 → 工具 完成。
	legacy := "用户问我有那些 function calling。\n直接列清单就行。\n不需要调工具。\n" +
		"[appraisal] 正在体会这句话背后的东西…\n" +
		"[recall] 回想与之相关的事…\n" +
		"[tool] 调用 now…\n" +
		"[done] （这一轮用了 不到一分钟）"
	got := reorderLegacyThought(legacy)
	want := "[appraisal] 正在体会这句话背后的东西…\n" +
		"[recall] 回想与之相关的事…\n" +
		"[reasoning] 用户问我有那些 function calling。\n直接列清单就行。\n不需要调工具。\n" +
		"[tool] 调用 now…\n" +
		"[done] （这一轮用了 不到一分钟）"
	if got != want {
		t.Errorf("时间线未修正:\nwant:\n%s\n\ngot:\n%s", want, got)
	}
	// 幂等：再跑一次不能再变
	if again := reorderLegacyThought(got); again != got {
		t.Errorf("重复执行不幂等:\n%s", again)
	}
}

func TestReorderLegacyThoughtLeavesNewFormatAlone(t *testing.T) {
	// 新格式：推理带 [reasoning] 前缀且就在真实位置，不能被搬动。
	newFmt := "[appraisal] 体会…\n[recall] 回想…\n[reasoning] 用户问工具清单，直接列。\n[tool] 调用 now…\n[done] 完成。"
	if got := reorderLegacyThought(newFmt); got != newFmt {
		t.Errorf("新格式被改动了:\n%s", got)
	}
	// 整条都没有 stage 行 = 整条就是推理，补前缀正确归类（前端会显示成「推理」）。
	plain := "第一行推理。\n第二行推理。"
	if got := reorderLegacyThought(plain); got != "[reasoning] "+plain {
		t.Errorf("整条推理未补上前缀:\n%s", got)
	}
	// 剩余行里还混着无标签文本时同样无法判定，保持原样。
	mixed := "推理甲。\n[appraisal] 体会…\n推理乙。"
	if got := reorderLegacyThought(mixed); got != mixed {
		t.Errorf("无法判定位置时不应改动:\n%s", got)
	}
}

func TestJoinThoughtFragmentsKeepsWordsStuckTogether(t *testing.T) {
	// 单词内部被切开时两边都没有空格，必须直接相拼：
	// "need"/"led" → "needled"（"a bit needled" 即「有点被刺到」），而不是 "need led"。
	got := JoinThoughtFragments("He seems a bit need\nled. I should respond honestly, with\n a bit of self-awareness.")
	if strings.Contains(got, "need led") {
		t.Errorf("单词内部断行被错误地插了空格:\n%s", got)
	}
	if !strings.Contains(got, "needled. I should respond honestly, with a bit of self-awareness.") {
		t.Errorf("单词内部断行未正确粘合:\n%s", got)
	}
}
