package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/store"
)

// 主动分享：share 工具。
//
// 前面那些模态工具（see_image / hear_audio / watch_video）解决的是「用户给的，
// 我怎么看见」；这里解决的是反方向——「我看到了一个不错的东西，怎么给对方看」。
// 用户明确要求补上这个能力：图片、网页、文件、音频、视频都要能分享。
//
// 与 Attach 对称的设计：
//   - 成功：返回一个 store.Share，前端渲染成卡片（图片可预览、网页可点开、文件可下载）；
//     同时给它一小段文本结果告诉模型「已送达」，但不要求它在回答里复述。
//   - 失败：返回说明文本，不中断工具循环，模型可以如实告诉用户「这个我分享不了」。

// shareMaxBytes 限制主动分享的本地文件大小。
// 和附件一样按 8MB 控制，避免一次把磁盘与带宽打满。
const shareMaxBytes = 8 << 20

// shareTool 构造 share 工具。
//
// uploadsDir 是浏览器可达的目录（<data_dir>/uploads）：本地文件必须复制到这里，
// 否则前端拿到的会是服务器文件系统路径，浏览器根本访问不到。
func shareTool(uploadsDir string) ToolImpl {
	return ToolImpl{
		Def: llm.Tool{
			Name: "share",
			Description: "把你找到或做好的东西主动分享给对方：一张图片、一段音频、一段视频、一个网页链接，或一个本地文件。" +
				"用它把资源交到对方手里，而不是只在文字里描述。\n" +
				"- kind=image/audio/video/file 时用 path（本地文件）或 url（直链）；\n" +
				"- kind=link 时用 url（网页地址），title 写清标题。\n" +
				"note 写一句「为什么想到给你看」，会显示在卡片上。不要在同一条消息里反复分享同一个东西。",
			Schema: schema(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind": map[string]any{
						"type":        "string",
						"enum":        []string{"image", "audio", "video", "link", "file"},
						"description": "资源类型",
					},
					"title": map[string]any{"type": "string", "description": "标题，一句话说清这是什么"},
					"note":  map[string]any{"type": "string", "description": "为什么想分享给它（可选，一句口语化的话）"},
					"url": map[string]any{
						"type":        "string",
						"description": "网页地址或远程直链（http/https）。kind=link 时必填",
					},
					"path": map[string]any{
						"type":        "string",
						"description": "本地文件路径（图片/音频/视频/文件）。会复制到可访问目录后再分享",
					},
					"preview": map[string]any{
						"type": "string",
						"enum": PreviewFormats,
						"description": "用哪种方式预览（强烈建议填，尤其是表格/文本/代码）。" +
							"浏览器只能按扩展名和 MIME 猜，而导出的 .xls 常常其实是 HTML 表格、" +
							"CSV 可能是分号或制表符分隔、.log 可能是 JSON——你读过内容，比扩展名可靠。" +
							"table=当表格渲染（表格文件或分隔文本都行）；" +
							"text=纯文本；code=带等宽字体的代码；" +
							"markdown=按 Markdown 渲染；json=格式化 JSON；" +
							"csv=逗号分隔；tsv=制表符分隔；html=按网页渲染；" +
							"pdf=交给浏览器阅读器；docx=Word；image/audio/video=对应媒体播放器。" +
							"拿不准就留空，前端会按扩展名兜底。",
					},
				},
				"required": []string{"kind", "title"},
			}),
		},
		Share: func(ctx context.Context, args json.RawMessage) (*store.Share, string) {
			return doShare(ctx, uploadsDir, args)
		},
	}
}

func doShare(ctx context.Context, uploadsDir string, args json.RawMessage) (*store.Share, string) {
	var a struct {
		Kind    string `json:"kind"`
		Title   string `json:"title"`
		Note    string `json:"note"`
		URL     string `json:"url"`
		Path    string `json:"path"`
		Preview string `json:"preview"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, "参数解析失败：" + err.Error()
	}
	kind := strings.ToLower(strings.TrimSpace(a.Kind))
	title := strings.TrimSpace(a.Title)
	if title == "" {
		title = "未命名"
	}
	sh := &store.Share{Kind: kind, Title: truncateRunes(title, 120), Note: truncateRunes(strings.TrimSpace(a.Note), 300)}
	// 模型显式指定的预览方式优先；不认识的值直接丢掉（前端会兜底），
	// 不要把一个乱写的值透到界面上去。
	sh.Preview = normalizePreview(a.Preview)

	addr := strings.TrimSpace(a.URL)
	if addr == "" {
		addr = strings.TrimSpace(a.Path)
	}
	addr = strings.Trim(addr, `"'`)
	if addr == "" {
		return nil, "没有给 url 或 path，不知道要分享什么"
	}

	// ---- 外链：网页或远程直链 ----
	if isHTTPURL(addr) {
		u, err := url.Parse(addr)
		if err != nil || u.Host == "" {
			return nil, "链接格式不对：" + addr
		}
		sh.URL = u.String()
		sh.Site = u.Host
		// 后缀能确定类型时以扩展名为准：模型说 kind=image 但地址是 .mp4，
		// 信扩展名更保险；辨认不出来时才用它自己声明的 kind。
		if byExt := classifyShareURL(u); byExt != "link" || kind == "" || kind == "file" {
			kind = byExt
		}
		sh.Kind = kind
		// 外链的 MIME / 大小只有本地文件才知道；网页没有大小，留空即可。
		if kind != "link" {
			// 尝试 HEAD 一次拿 Content-Type / Length，失败也无所谓。
			if mime, size := probeRemote(ctx, u.String()); mime != "" {
				sh.Mime = mime
				sh.Size = size
			}
		}
		return sh, ""
	}

	// ---- 本地文件：必须复制进可访问目录 ----
	p := addr
	if !filepath.IsAbs(p) {
		if _, err := os.Stat(p); err != nil {
			if home, herr := os.UserHomeDir(); herr == nil {
				if alt := filepath.Join(home, p); fileExists(alt) {
					p = alt
				}
			}
		}
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, "读不到这个文件：" + p
	}
	if st.IsDir() {
		return nil, "这是一个目录，不是文件：" + p
	}
	if st.Size() > shareMaxBytes {
		return nil, fmt.Sprintf("文件太大（%.1fMB），我这边最多能分享 %dMB：%s",
			float64(st.Size())/(1<<20), shareMaxBytes>>20, p)
	}
	if uploadsDir == "" {
		return nil, "当前没有可用的分享目录，无法把这个文件交给你"
	}
	if err := os.MkdirAll(uploadsDir, 0o755); err != nil {
		return nil, "创建分享目录失败：" + err.Error()
	}

	name := filepath.Base(p)
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	dst := filepath.Join(uploadsDir, fmt.Sprintf("share-%s-%s%s", time.Now().Format("20060102"), randHex(6)+"-"+truncateFilename(base), ext))
	if err := copyFile(p, dst); err != nil {
		return nil, "复制文件失败：" + err.Error()
	}
	mime := guessMediaMime(name)
	if kind == "" || kind == "file" {
		kind = shareKindFromMime(mime)
	}
	sh.Kind = kind
	sh.Mime = mime
	sh.Size = st.Size()
	// 浏览器只认 /api/uploads/<file>，与附件走同一个出口。
	sh.URL = "/api/uploads/" + filepath.Base(dst)
	return sh, ""
}

// isHTTPURL 判断是不是 http(s) 外链。
func isHTTPURL(s string) bool {
	l := strings.ToLower(s)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

// classifyShareURL 根据路径后缀猜外链类型（网页默认按 link）。
func classifyShareURL(u *url.URL) string {
	ext := strings.ToLower(path.Ext(u.Path))
	if _, ok := imageTypes[ext]; ok {
		return llm.BlockImage
	}
	if _, ok := audioTypes[ext]; ok {
		return llm.BlockAudio
	}
	if _, ok := videoTypes[ext]; ok {
		return llm.BlockVideo
	}
	return "link"
}

// shareKindFromMime 把 MIME 折成分享卡片用的类型。
func shareKindFromMime(mime string) string {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return llm.BlockImage
	case strings.HasPrefix(mime, "audio/"):
		return llm.BlockAudio
	case strings.HasPrefix(mime, "video/"):
		return llm.BlockVideo
	}
	return "file"
}

// probeRemote 用 HEAD 探一下远程资源的类型与大小，失败就返回空。
// 不重试、不跟随太多跳转：这只是让卡片多显示一行信息，拿不到不影响分享。
func probeRemote(ctx context.Context, u string) (string, int64) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return "", 0
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; JarvisAgent/1.0)")
	client := &http.Client{Timeout: 6 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", 0
	}
	mime := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if i := strings.IndexByte(mime, ';'); i >= 0 {
		mime = strings.TrimSpace(mime[:i])
	}
	return mime, resp.ContentLength
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(in, shareMaxBytes+1)); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

// guessMediaMime 按扩展名推 MIME（复用模态工具的映射表）。
func guessMediaMime(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	for _, m := range []map[string]string{imageTypes, audioTypes, videoTypes} {
		if v, ok := m[ext]; ok {
			return v
		}
	}
	switch ext {
	case ".pdf":
		return "application/pdf"
	case ".txt", ".md", ".log":
		return "text/plain"
	case ".json":
		return "application/json"
	case ".csv":
		return "text/csv"
	case ".tsv":
		return "text/tab-separated-values"
	case ".zip":
		return "application/zip"
	// 网页与文本类。之前这些全落到 application/octet-stream，
	// 卡片上就显示成一个「二进制包」，前端也只能靠模型给的 preview 兜底。
	case ".html", ".htm":
		return "text/html"
	case ".css":
		return "text/css"
	case ".js", ".mjs":
		return "text/javascript"
	case ".xml":
		return "application/xml"
	case ".svg":
		return "image/svg+xml"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".doc":
		return "application/msword"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".xls":
		return "application/vnd.ms-excel"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	}
	return "application/octet-stream"
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// truncateFilename 让随机前缀之外的部分保持短且安全。
func truncateFilename(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', 0:
			return '-'
		}
		if r < 0x20 {
			return -1
		}
		return r
	}, s)
	return truncateRunes(s, 40)
}

func truncateRunes(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}

// PreviewFormats 是 share 工具允许模型指定的预览格式。
//
// 与前端 DocPreview 的 PREVIEW_FORMATS 必须保持一致（前端有同名常量，
// 因为 TS 侧要拿它做类型与兜底）。多一个少一个都会造成「模型说 table、
// 界面还是当文本」这种哑失败，所以两边都列全。
var PreviewFormats = []string{
	"table",    // 当表格渲染（xlsx/xls/csv/tsv，或其实是分隔文本的其它后缀）
	"csv",      // 明确按逗号分隔
	"tsv",      // 明确按制表符分隔
	"json",     // 格式化 JSON
	"text",     // 纯文本
	"code",     // 代码（等宽 + 行号）
	"markdown", // Markdown
	"html",     // 网页
	"pdf",      // 浏览器原生阅读器
	"docx",     // Word
	"image",
	"audio",
	"video",
}

// previewSet 用于 O(1) 校验。
var previewSet = func() map[string]bool {
	m := make(map[string]bool, len(PreviewFormats))
	for _, f := range PreviewFormats {
		m[f] = true
	}
	return m
}()

// normalizePreview 把模型给的预览提示折成合法值；不认识就返回空。
//
// 允许几个同义写法（spreadsheet / sheet / excel → table，plain / txt → text），
// 因为模型即使被要求用枚举也偶尔会写近义词，直接丢掉太浪费它读过的内容。
func normalizePreview(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	v = strings.TrimPrefix(v, ".")
	switch v {
	case "":
		return ""
	case "spreadsheet", "sheet", "excel", "grid":
		return "table"
	// xlsx / xls / ods 是 **ZIP 二进制容器**，不能归一到 table——
	// table 在前端的语义是「分隔文本表格」，会走 fetch().text() 把 ZIP
	// 当字符读，整表乱码。这里返回空，让前端按扩展名/MIME 走表格解析器。
	case "xlsx", "xls", "xlsm", "xlsb", "ods":
		return ""
	case "plain", "txt", "plaintext", "log":
		return "text"
	case "source", "program", "snippet":
		return "code"
	case "md":
		return "markdown"
	case "htm":
		return "html"
	case "word", "doc":
		return "docx"
	case "pic", "picture", "photo":
		return "image"
	case "sound", "music":
		return "audio"
	case "movie", "mp4":
		return "video"
	}
	if previewSet[v] {
		return v
	}
	return ""
}
