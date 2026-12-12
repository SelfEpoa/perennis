package agent

import (
	"fmt"
	"strings"

	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// 附件只传元数据（用户明确要求）：
// 前端选中 / 粘贴文件后，后端把文件落到本地 uploads 目录，
// 但发给模型的只有「名字 / 类型 / 大小 / 路径」这一小段文字。
// 模型要不要真的“看”它，由它自己按当前配置声明的模态去调 see_image / hear_audio /
// watch_video。这样即使模型不支持该模态，也不会因为塞了二进制而把整个请求打挂。

// RenderAttachments 把附件元数据渲染成一段给模型看的说明。
// modalities 是当前模型声明的输入模态，用于告诉模型哪些能看、哪些只能当普通文件处理。
func RenderAttachments(atts []store.Attachment, modalities []string) string {
	if len(atts) == 0 {
		return ""
	}
	enabled := map[string]bool{config.ModalityText: true}
	for _, m := range modalities {
		enabled[strings.ToLower(strings.TrimSpace(m))] = true
	}

	var sb strings.Builder
	sb.WriteString("【用户附上了这些文件（这里只有元数据，没有内容）】")
	for i, a := range atts {
		addr := a.Path
		if addr == "" {
			addr = "（未落盘，只有元数据）"
		}
		fmt.Fprintf(&sb, "\n%d. %s｜%s｜%s｜%s", i+1, a.Name, humanSize(a.Size), orDash(a.Mime), addr)
	}

	var canSee, cantSee []string
	for _, a := range atts {
		switch a.Kind {
		case llm.BlockImage:
			if enabled[llm.BlockImage] {
				canSee = append(canSee, "see_image")
			} else {
				cantSee = append(cantSee, a.Name+"（图片，但当前模型未声明 image 模态）")
			}
		case llm.BlockAudio:
			if enabled[llm.BlockAudio] {
				canSee = append(canSee, "hear_audio")
			} else {
				cantSee = append(cantSee, a.Name+"（音频，但当前模型未声明 audio 模态）")
			}
		case llm.BlockVideo:
			if enabled[llm.BlockVideo] {
				canSee = append(canSee, "watch_video")
			} else {
				cantSee = append(cantSee, a.Name+"（视频，但当前模型未声明 video 模态）")
			}
		}
	}
	if len(canSee) > 0 {
		uniq := dedupeStrings(canSee)
		sb.WriteString("\n你可以调用 " + strings.Join(uniq, " / ") +
			" 并传入上面的路径来真正读取内容；读到了就直接回答，不要描述“我收到了一个文件”。")
	}
	if len(cantSee) > 0 {
		sb.WriteString("\n下面这些当前看不了，只能当作文件名信息参考，必要时如实告诉用户：" +
			strings.Join(cantSee, "；"))
	}
	sb.WriteString("\n（这些文件是用户主动附上的，可以当作对话的一部分引用。）")
	return sb.String()
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "未知类型"
	}
	return s
}

func humanSize(n int64) string {
	switch {
	case n <= 0:
		return "大小未知"
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	}
	return fmt.Sprintf("%.1fGB", float64(n)/(1024*1024*1024))
}

// KindFromMime 把 MIME 粗分成 image / audio / video / file，用于元数据展示与工具选择。
func KindFromMime(mime, name string) string {
	m := strings.ToLower(strings.TrimSpace(mime))
	if i := strings.IndexByte(m, ';'); i >= 0 {
		m = strings.TrimSpace(m[:i])
	}
	switch {
	case strings.HasPrefix(m, "image/"):
		return llm.BlockImage
	case strings.HasPrefix(m, "audio/"):
		return llm.BlockAudio
	case strings.HasPrefix(m, "video/"):
		return llm.BlockVideo
	}
	// 浏览器有时给空 MIME（尤其是粘贴的截图），退回看扩展名。
	ext := strings.ToLower(name)
	if i := strings.LastIndexByte(ext, '.'); i >= 0 {
		ext = ext[i:]
	} else {
		ext = ""
	}
	if _, ok := imageTypes[ext]; ok {
		return llm.BlockImage
	}
	if _, ok := audioTypes[ext]; ok {
		return llm.BlockAudio
	}
	if _, ok := videoTypes[ext]; ok {
		return llm.BlockVideo
	}
	return "file"
}
