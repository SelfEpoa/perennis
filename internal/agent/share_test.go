package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 本地文件分享成功后必须是浏览器可达的 /api/uploads/<file>，而不是服务端路径。
func TestShareLocalFileCopiesToUploads(t *testing.T) {
	dir := t.TempDir()
	uploads := filepath.Join(dir, "uploads")

	// 造一张假 PNG。
	src := filepath.Join(dir, "cat.png")
	if err := os.WriteFile(src, []byte("\x89PNG fake bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := shareTool(uploads)
	args, _ := json.Marshal(map[string]any{
		"kind":  "image",
		"title": "一只猫",
		"note":  "看着挺像你说的那只",
		"path":  src,
	})
	sh, fail := tool.Share(context.Background(), args)
	if sh == nil {
		t.Fatalf("分享失败：%s", fail)
	}
	if !strings.HasPrefix(sh.URL, "/api/uploads/") {
		t.Fatalf("URL 必须是浏览器可达的 /api/uploads/，实际 %q", sh.URL)
	}
	if sh.Kind != "image" || sh.Mime != "image/png" {
		t.Fatalf("类型识别不对：kind=%q mime=%q", sh.Kind, sh.Mime)
	}
	if sh.Size != int64(len("\x89PNG fake bytes")) {
		t.Fatalf("大小不对：%d", sh.Size)
	}
	copied := filepath.Join(uploads, filepath.Base(sh.URL))
	if _, err := os.Stat(copied); err != nil {
		t.Fatalf("文件没有复制到 uploads：%v", err)
	}
}

// 网页链接不需要复制文件，直接透传原 URL 并带上站点名。
func TestShareLinkPassesThrough(t *testing.T) {
	tool := shareTool(t.TempDir())
	args, _ := json.Marshal(map[string]any{
		"kind":  "link",
		"title": "Go 1.25 发布说明",
		"url":   "https://go.dev/blog/go1.25",
	})
	sh, fail := tool.Share(context.Background(), args)
	if sh == nil {
		t.Fatalf("分享失败：%s", fail)
	}
	if sh.URL != "https://go.dev/blog/go1.25" {
		t.Fatalf("URL 被改动了：%q", sh.URL)
	}
	if sh.Site != "go.dev" {
		t.Fatalf("站点名不对：%q", sh.Site)
	}
	if sh.Kind != "link" {
		t.Fatalf("kind 应为 link，实际 %q", sh.Kind)
	}
}

// 远程图片直链要能识别成 image，而不是一律当网页。
func TestShareRemoteImageByExtension(t *testing.T) {
	tool := shareTool(t.TempDir())
	args, _ := json.Marshal(map[string]any{
		"kind":  "image",
		"url":   "https://example.com/a/b/cat.mp4",
		"title": "视频",
	})
	sh, fail := tool.Share(context.Background(), args)
	if sh == nil {
		t.Fatalf("分享失败：%s", fail)
	}
	if sh.Kind != "video" {
		t.Fatalf("按后缀应识别成 video，实际 %q", sh.Kind)
	}
}

// 不存在的文件要给出可读失败信息，而不是 panic 或静默成功。
func TestShareMissingFileFails(t *testing.T) {
	tool := shareTool(t.TempDir())
	args, _ := json.Marshal(map[string]any{"kind": "file", "path": "/nonexistent/zzz.bin"})
	sh, fail := tool.Share(context.Background(), args)
	if sh != nil {
		t.Fatal("文件不存在却分享成功了")
	}
	if !strings.Contains(fail, "读不到") {
		t.Fatalf("失败信息不明确：%q", fail)
	}
}

// 目录不能被当文件分享。
func TestShareRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	tool := shareTool(filepath.Join(dir, "uploads"))
	args, _ := json.Marshal(map[string]any{"kind": "file", "path": dir})
	sh, fail := tool.Share(context.Background(), args)
	if sh != nil {
		t.Fatal("目录被当成文件分享了")
	}
	if !strings.Contains(fail, "目录") {
		t.Fatalf("失败信息不明确：%q", fail)
	}
}

// TestSharePreviewHint 模型可以指定预览格式，前端据此选择渲染器。
//
// 动机：扩展名和 MIME 经常骗人——导出的「.xls」其实是 HTML 表格、
// 用 .txt 存的 CSV、内容是 JSON 的 .log。只有读过内容的一方知道该怎么渲染，
// 所以让 share 工具带上 preview 提示，成功率比纯靠扩展名高得多。
func TestSharePreviewHint(t *testing.T) {
	dir := t.TempDir()
	uploads := filepath.Join(dir, "uploads")
	// 一个后缀是 .txt、内容是分号分隔表的文件（正是「扩展名骗人」的典型）
	src := filepath.Join(dir, "部门表.txt")
	if err := os.WriteFile(src, []byte("姓名;部门\n赵一;研发\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ give, want string }{
		{"table", "table"},
		{"csv", "csv"},
		{"tsv", "tsv"},
		// 同义词要折回枚举值，不能因为模型写了近义词就丢掉它读过内容的信息
		{"spreadsheet", "table"},
		{"excel", "table"},
		// xlsx/xls/ods 是 ZIP 二进制容器，不能当 table（文本表格）——
		// 那会让前端 fetch().text() 把 ZIP 当字符读，整表乱码。
		// 返回空串让前端按扩展名走 SheetJS 解析。
		{"xlsx", ""},
		{"xls", ""},
		{"ods", ""},
		{"plain", "text"},
		{"txt", "text"},
		{"log", "text"},
		{"md", "markdown"},
		{"htm", "html"},
		{"word", "docx"},
		{"source", "code"},
		{"json", "json"},
		{"TABLE", "table"},
		{"  table  ", "table"},
		{".table", "table"},
		// 不认识的值必须丢掉，不能把乱写的东西透到界面上
		{"", ""},
		{"whatever", ""},
		{"pdfx", ""},
	}
	for _, c := range cases {
		args, _ := json.Marshal(map[string]any{
			"kind":    "file",
			"title":   "部门表.txt",
			"path":    src,
			"preview": c.give,
		})
		sh, fail := shareTool(uploads).Share(context.Background(), args)
		if sh == nil {
			t.Fatalf("preview=%q 分享失败：%s", c.give, fail)
		}
		if sh.Preview != c.want {
			t.Errorf("preview=%q 应归一化为 %q，实际 %q", c.give, c.want, sh.Preview)
		}
	}
}

// TestSharePreviewFormatListMatchesFrontend 防止前后端清单漂移。
//
// 前端 DocPreview 的 PREVIEW_FORMATS 必须与这里一一对应；多一个少一个
// 都会造成「模型说 table、界面还是当文本」这种哑失败。
// 这个测试读前端源码文本做交叉校验（前端没有 Go 类型可共享）。
func TestSharePreviewFormatListMatchesFrontend(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "components", "DocPreview.tsx"))
	if err != nil {
		t.Skipf("读不到前端源码（可能不在仓库根运行）：%v", err)
	}
	src := string(raw)
	for _, f := range PreviewFormats {
		// 前端用 `'table',` 这种单引号写法列在 PREVIEW_FORMATS 里
		if !strings.Contains(src, "'"+f+"'") {
			t.Errorf("前端 PREVIEW_FORMATS 缺少 %q（后端已声明）", f)
		}
	}
}

// 分享网页时 MIME 曾是 application/octet-stream：卡片上显示成一个「二进制包」，
// 前端只能靠模型给的 preview 兜底。扩展名→MIME 的映射必须覆盖文本与 Office 类型。
func TestGuessMediaMimeCoversDocsAndWeb(t *testing.T) {
	cases := map[string]string{
		"page.html": "text/html",
		"page.htm":  "text/html",
		"style.css": "text/css",
		"app.js":    "text/javascript",
		"data.xml":  "application/xml",
		"logo.svg":  "image/svg+xml",
		"doc.docx":  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"book.xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"deck.pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
		"a.txt":     "text/plain",
		"a.csv":     "text/csv",
		"a.png":     "image/png",
		"a.mp3":     "audio/mpeg",
		"a.mp4":     "video/mp4",
		"a.pdf":     "application/pdf",
		"weird.bin": "application/octet-stream",
	}
	for name, want := range cases {
		if got := guessMediaMime(name); got != want {
			t.Errorf("guessMediaMime(%q) = %q，期望 %q", name, got, want)
		}
	}
}

// 二进制表格容器（xlsx/xls/ods 都是 ZIP）绝不能归一成 "table"：
// table 在前端意味着「分隔文本表格」，会走 fetch().text() 把 ZIP 当字符读，
// 结果是整表乱码。这条曾经真实发生过——模型对 .xlsx 填 preview="xlsx"，
// 后端归一成 table，前端就渲染出一屏 PK\x03\x04。
func TestNormalizePreviewKeepsBinaryContainersOutOfTable(t *testing.T) {
	for _, in := range []string{"xlsx", "xls", "xlsm", "xlsb", "ods", "XLSX", ".xlsx"} {
		if got := normalizePreview(in); got != "" {
			t.Errorf("normalizePreview(%q) = %q，二进制表格应返回空串让前端按扩展名走 sheet", in, got)
		}
	}
	// 纯文本表格仍应通过：这是正常路径，不能一起改坏。
	// csv / tsv 保留原值（前端要用它决定分隔符），其余归一到 table。
	for _, in := range []string{"table", "sheet", "excel", "grid"} {
		if got := normalizePreview(in); got != "table" {
			t.Errorf("normalizePreview(%q) = %q，应为 table", in, got)
		}
	}
	for _, in := range []string{"csv", "tsv"} {
		if got := normalizePreview(in); got != in {
			t.Errorf("normalizePreview(%q) = %q，应保留原值（前端据此选分隔符）", in, got)
		}
	}
}
