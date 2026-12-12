package agent

import (
	"strings"
	"testing"

	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// 附件只传元数据：渲染结果里必须有名字/大小/路径，但不该出现任何文件内容。
func TestRenderAttachmentsMetadataOnly(t *testing.T) {
	atts := []store.Attachment{
		{Name: "猫.png", Mime: "image/png", Size: 2048, Kind: llm.BlockImage, Path: "/data/uploads/猫.png"},
		{Name: "歌.mp3", Mime: "audio/mpeg", Size: 3 << 20, Kind: llm.BlockAudio, Path: "/data/uploads/歌.mp3"},
	}
	out := RenderAttachments(atts, []string{"image", "audio"})
	for _, want := range []string{"猫.png", "2.0KB", "歌.mp3", "3.0MB", "/data/uploads/猫.png", "see_image", "hear_audio"} {
		if !strings.Contains(out, want) {
			t.Fatalf("渲染结果缺少 %q：\n%s", want, out)
		}
	}
}

// 没声明 image 模态时，要明确告诉模型「看不了」，而不是让它去调一个不存在的工具。
func TestRenderAttachmentsRespectsModalities(t *testing.T) {
	atts := []store.Attachment{
		{Name: "猫.png", Mime: "image/png", Size: 100, Kind: llm.BlockImage, Path: "/x/猫.png"},
	}
	out := RenderAttachments(atts, nil)
	if strings.Contains(out, "see_image") {
		t.Fatalf("没声明 image 模态却提示可以调 see_image：\n%s", out)
	}
	if !strings.Contains(out, "image 模态") {
		t.Fatalf("应说明当前看不了图片：\n%s", out)
	}
}

// 浏览器粘贴截图常常没有 MIME，靠扩展名兜底。
func TestKindFromMime(t *testing.T) {
	cases := []struct{ mime, name, want string }{
		{"image/png", "a.png", llm.BlockImage},
		{"IMAGE/JPEG; charset=binary", "a.jpg", llm.BlockImage},
		{"", "a.mp4", llm.BlockVideo},
		{"", "a.wav", llm.BlockAudio},
		{"application/pdf", "a.pdf", "file"},
		{"", "无扩展名", "file"},
	}
	for _, c := range cases {
		if got := KindFromMime(c.mime, c.name); got != c.want {
			t.Fatalf("KindFromMime(%q,%q)=%q，期望 %q", c.mime, c.name, got, c.want)
		}
	}
}

// 历史合并时附件说明必须跟着用户消息走。
func TestBuildHistoryCarriesAttachments(t *testing.T) {
	msgs := []*store.Message{{
		Role:    "user",
		Content: "看看这个",
		Attachments: []store.Attachment{
			{Name: "图.png", Mime: "image/png", Size: 10, Kind: llm.BlockImage, Path: "/u/图.png"},
		},
	}}
	out := buildHistory(msgs, "贾维斯", []string{"image"})
	if len(out) != 1 {
		t.Fatalf("应只有一条消息，实际 %d", len(out))
	}
	text := out[0].PlainText()
	if !strings.Contains(text, "看看这个") || !strings.Contains(text, "图.png") {
		t.Fatalf("附件元数据没进历史：%q", text)
	}
}
