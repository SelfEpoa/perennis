package server

import "testing"

// HTML 分享曾经被 guessMime 判成 application/octet-stream：卡片上显示
// 「二进制包」，前端只能靠模型给的 preview 兜底。MIME 必须说对。
func TestGuessMimeKnowsTextFormats(t *testing.T) {
	cases := map[string]string{
		"a.html": "text/html",
		"a.htm":  "text/html",
		"a.css":  "text/css",
		"a.js":   "text/javascript",
		"a.csv":  "text/csv",
		"a.tsv":  "text/tab-separated-values",
		"a.xml":  "application/xml",
		"a.svg":  "image/svg+xml",
		"a.png":  "image/png",
		"a.pdf":  "application/pdf",
		"a.docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"a.unk":  "application/octet-stream",
	}
	for name, want := range cases {
		if got := guessMime(name); got != want {
			t.Errorf("guessMime(%q) = %q，期望 %q", name, got, want)
		}
	}
}

// SVG 是 XML，能内嵌 <script> 与 onload；同源 inline 渲染等于存储型 XSS。
// 早期用 strings.HasPrefix(mime, "image/") 会把它一起放过。
func TestInlineSafeRejectsScriptableTypes(t *testing.T) {
	mustBeInline := []string{"image/png", "image/jpeg", "application/pdf", "text/plain", "audio/mpeg"}
	for _, m := range mustBeInline {
		if !inlineSafe(m) {
			t.Errorf("inlineSafe(%q) = false，应当允许内联", m)
		}
	}
	mustNotBeInline := []string{
		"image/svg+xml", // 可执行脚本
		"text/html",
		"text/xml",
		"application/xhtml+xml",
		"text/javascript",
		"text/csv", // 逗号/制表符文本由前端解析，不需要同源内联
	}
	for _, m := range mustNotBeInline {
		if inlineSafe(m) {
			t.Errorf("inlineSafe(%q) = true，这是可执行/不可信内容，必须走下载", m)
		}
	}
}
