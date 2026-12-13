package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/agent"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// 上传接口的定位：
//
// 用户明确要求「输入框补上传文件与粘贴文件，只发元数据」。
// 所以这里分两步：
//  1. POST /api/uploads 收二进制、落到 <data_dir>/uploads/，回一份元数据；
//  2. 前端把这**份元数据**塞进 POST /api/chat 的 attachments 字段。
//
// 聊天请求本身只带元数据，绝不带文件内容——内容由模型自己按模态调
// see_image / hear_audio / watch_video 去读。这样即使模型不支持某模态，
// 也只是一段文字说明，不会把请求打挂。

// maxUploadBytes 限制单个文件大小，和 mediaMaxBytes 保持同一量级（8MB）。
const maxUploadBytes = 8 << 20

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes+1<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeErr(w, 400, "上传解析失败: "+err.Error())
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "缺少 file 字段")
		return
	}
	defer file.Close()
	if hdr.Size > maxUploadBytes {
		writeErr(w, 413, fmt.Sprintf("文件太大（%s），上限 8MB", humanBytes(hdr.Size)))
		return
	}

	name := sanitizeFilename(hdr.Filename)
	if name == "" {
		name = "attachment"
	}
	dir := filepath.Join(s.cfg.DataDir, "uploads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErr(w, 500, "创建上传目录失败: "+err.Error())
		return
	}
	// 目标文件名带随机前缀，避免同名覆盖与路径穿越。
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(filepath.Base(name), ext)
	abs := filepath.Join(dir, fmt.Sprintf("%s-%s%s", time.Now().Format("20060102"), randHex(6)+"-"+trunc(base, 40), ext))

	dst, err := os.OpenFile(abs, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		writeErr(w, 500, "保存文件失败: "+err.Error())
		return
	}
	written, copyErr := io.Copy(dst, io.LimitReader(file, maxUploadBytes+1))
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(abs)
		writeErr(w, 500, "写入文件失败: "+fmt.Sprint(firstErr(copyErr, closeErr)))
		return
	}
	if written > maxUploadBytes {
		_ = os.Remove(abs)
		writeErr(w, 413, "文件太大，上限 8MB")
		return
	}

	mime := strings.TrimSpace(hdr.Header.Get("Content-Type"))
	if mime == "" || mime == "application/octet-stream" {
		mime = guessMime(name)
	}
	writeJSON(w, 200, store.Attachment{
		Name: name,
		Mime: mime,
		Size: written,
		Kind: agent.KindFromMime(mime, name),
		Path: abs,
		// URL 是浏览器可直取的地址（预览/下载用），与本地 Path 解耦：
		// 前端永远不需要知道服务端文件系统路径。
		URL: "/api/uploads/" + filepath.Base(abs),
	})
}

// serveUpload 把上传目录里的文件回给浏览器。
//
// 安全性：path 参数只接受一个纯文件名（sanitizeFilename + Base），
// 任何带目录成分的请求都会被 filepath.Base 抹成文件名，配合 uploads 根目录
// 拼回去之后并不能逃出目录；目录外不存在同名文件则返回 404。
//
// 行为：
//   - 图片 / 音频 / 视频 / PDF / 文本：inline，可直接在新标签页预览；
//   - 其他类型：attachment，触发浏览器下载。
func (s *Server) serveUpload(w http.ResponseWriter, r *http.Request) {
	name := sanitizeFilename(r.PathValue("name"))
	if name == "" {
		writeErr(w, 404, "文件不存在")
		return
	}
	dir := filepath.Join(s.cfg.DataDir, "uploads")
	abs := filepath.Join(dir, name)
	// 双保险：解析后的路径必须仍在 uploads 目录内。
	if rel, err := filepath.Rel(dir, abs); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		writeErr(w, 404, "文件不存在")
		return
	}
	st, err := os.Stat(abs)
	if err != nil || st.IsDir() {
		writeErr(w, 404, "文件不存在")
		return
	}

	mime := guessMime(name)
	// 只对可以安全内联的类型开 inline；HTML/SVG 这类能执行脚本的一律下载，
	// 否则上传一个 svg 就能在同源下跑任意脚本（存储型 XSS）。
	if inlineSafe(mime) {
		w.Header().Set("Content-Disposition", "inline; filename=\""+name+"\"")
	} else {
		w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeFile(w, r, abs)
}

// inlineSafe 判断某 MIME 能否直接内联渲染。
//
// 默认拒绝，只枚举白名单——并将其中的 **image/svg+xml 单独排除**：
// SVG 是 XML 文档，能内嵌 <script> 与事件属性，同源 inline 渲染它
// 与直接渲染 HTML 同样危险（存储型 XSS）。早期的
// `strings.HasPrefix(mime, "image/")` 会把它一起放过，是个真漏洞。
func inlineSafe(mime string) bool {
	switch mime {
	case "application/pdf",
		"image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/avif",
		"audio/mpeg", "audio/mp4", "audio/wav", "audio/ogg", "audio/flac",
		"video/mp4", "video/webm", "video/quicktime",
		"text/plain":
		return true
	}
	return false
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	}
	return hex.EncodeToString(b)
}

// sanitizeFilename 去掉路径成分与控制字符，只留一个安全的基础名。
func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == ':' || r == '*' || r == '?' ||
			r == '"' || r == '<' || r == '>' || r == '|' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(strings.Trim(name, "."))
	return name
}

func guessMime(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	case ".wav":
		return "audio/wav"
	case ".mp3":
		return "audio/mpeg"
	case ".m4a":
		return "audio/mp4"
	case ".ogg":
		return "audio/ogg"
	case ".flac":
		return "audio/flac"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".pdf":
		return "application/pdf"
	case ".txt", ".md":
		return "text/plain"
	case ".json":
		return "application/json"
	// HTML / 代码类：不参与 inlineSafe，永远以 attachment 下发（见下面
	// inlineSafe 的注释：同源下渲 HTML 等于存储型 XSS）。
	// 但 MIME 必须说对：卡片上显示 application/octet-stream 会让用户
	// （和前端嗅探）都以为这是个二进制包。
	case ".html", ".htm":
		return "text/html"
	case ".css":
		return "text/css"
	case ".js", ".mjs":
		return "text/javascript"
	case ".csv":
		return "text/csv"
	case ".tsv":
		return "text/tab-separated-values"
	case ".xml":
		return "application/xml"
	case ".svg":
		return "image/svg+xml"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".zip":
		return "application/zip"
	}
	return "application/octet-stream"
}

func humanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
}

func trunc(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}
