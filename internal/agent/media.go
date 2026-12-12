package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jarvis-agent/jarvis/internal/llm"
)

// 模态工具的行为约定（用户明确要求）：
//
//   - 用户在上给模型勾选「支持哪些模态」，勾了哪个就注册哪个工具；
//   - 调用时传入地址（本地路径 / http(s) / data:）；
//   - 成功：工具**不返回任何文本**，而是把媒体块注入上下文，
//     模型下一轮就能"看见"它；
//   - 失败：返回值就是失败信息（一段文本），不注入任何模态消息，也不报错。
//
// 为什么不报错：报错会中断整个工具循环，模型拿不到「图片读不出来」这个信息，
// 只能笼统地说"出错了"。把失败当普通文本结果回给它，它还能继续往下做事。

// mediaMaxBytes 限制单个媒体文件大小。base64 之后会膨胀 4/3，
// 8MB 原始数据大约 11MB 请求体，多数多模态端点能接受。
const mediaMaxBytes = 8 << 20

// imageTypes / audioTypes / videoTypes 是扩展名到 MIME 的映射。
var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp",
}

var audioTypes = map[string]string{
	".wav": "audio/wav", ".mp3": "audio/mpeg", ".m4a": "audio/mp4",
	".ogg": "audio/ogg", ".flac": "audio/flac", ".webm": "audio/webm",
}

var videoTypes = map[string]string{
	".mp4": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime",
	".mkv": "video/x-matroska", ".avi": "video/x-msvideo",
}

// loadMedia 把用户给的「地址」变成媒体块。
// 支持 data: URL、http(s) 直链、本地文件路径（相对进程工作目录或绝对路径）。
func loadMedia(ctx context.Context, kind, addr string) (*llm.Block, string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, "地址为空：请传入本地文件路径、http(s) 链接或 data: URL"
	}
	// 去掉引号与 file:// 前缀，方便模型直接把终端里的路径粘过来。
	addr = strings.Trim(addr, `"'`)
	addr = strings.TrimPrefix(addr, "file://")

	switch kind {
	case llm.BlockImage:
		return buildBlock(ctx, llm.BlockImage, addr, imageTypes)
	case llm.BlockAudio:
		return buildBlock(ctx, llm.BlockAudio, addr, audioTypes)
	case llm.BlockVideo:
		return buildBlock(ctx, llm.BlockVideo, addr, videoTypes)
	}
	return nil, "不支持的模态：" + kind
}

func buildBlock(ctx context.Context, kind, addr string, types map[string]string) (*llm.Block, string) {
	// data: URL 直接透传，不再解码。
	if strings.HasPrefix(addr, "data:") {
		if !strings.Contains(addr, ";base64,") {
			return nil, "data: URL 必须是 base64 编码"
		}
		return makeBlock(kind, addr, "", ""), ""
	}

	// http(s)：交给模型端点自己去取（多数多模态 API 支持传 URL）。
	if u, err := url.Parse(addr); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		return makeBlock(kind, addr, "", ""), ""
	}

	// 本地文件。
	path := addr
	if !filepath.IsAbs(path) {
		// 先按原样试（相对当前工作目录），失败再当作用户 home 下的相对路径。
		if _, err := os.Stat(path); err != nil {
			if home, herr := os.UserHomeDir(); herr == nil {
				if alt := filepath.Join(home, path); fileExists(alt) {
					path = alt
				}
			}
		}
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, "读不到文件：" + path
	}
	if st.IsDir() {
		return nil, "这是一个目录，不是文件：" + path
	}
	if st.Size() > mediaMaxBytes {
		return nil, fmt.Sprintf("文件太大（%.1fMB），上限 %dMB：%s",
			float64(st.Size())/(1<<20), mediaMaxBytes>>20, path)
	}
	ext := strings.ToLower(filepath.Ext(path))
	mime := types[ext]
	if mime == "" {
		return nil, fmt.Sprintf("不支持的扩展名 %q（支持：%s）", ext, joinKeys(types))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "读取失败：" + err.Error()
	}
	data := base64.StdEncoding.EncodeToString(raw)
	return makeBlock(kind, "", mime, data), ""
}

func makeBlock(kind, u, mime, data string) *llm.Block {
	b := &llm.Block{Type: kind, URL: u, MimeType: mime, Data: data}
	if kind == llm.BlockImage {
		// ImageURL 是早期字段，两个都填，适配器随便取。
		b.ImageURL = u
		if data != "" {
			b.ImageURL = "data:" + mime + ";base64," + data
		}
	}
	if kind == llm.BlockAudio && data != "" {
		b.AudioFormat = audioFormat(mime)
	}
	return b
}

func audioFormat(mime string) string {
	switch mime {
	case "audio/wav":
		return "wav"
	case "audio/mpeg":
		return "mp3"
	case "audio/mp4":
		return "m4a"
	case "audio/ogg":
		return "ogg"
	case "audio/flac":
		return "flac"
	case "audio/webm":
		return "webm"
	}
	return "wav"
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func joinKeys(m map[string]string) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	// 排序保证提示稳定，方便模型记忆。
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return strings.Join(out, " ")
}

// buildMediaTools 按用户声明的模态注册对应的工具。
func buildMediaTools(modalities []string) []ToolImpl {
	var out []ToolImpl
	enabled := map[string]bool{}
	for _, m := range modalities {
		enabled[strings.ToLower(strings.TrimSpace(m))] = true
	}

	if enabled[llm.BlockImage] {
		out = append(out, ToolImpl{
			Def: llm.Tool{
				Name: "see_image",
				Description: "看一张图片。参数传地址：本地文件路径、http(s) 链接或 data: URL。" +
					"调用成功后图片会直接进入你的上下文，你就能真正看到它；不需要也不应该再描述「我收到了」。",
				Schema: schema(map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url": map[string]any{
							"type":        "string",
							"description": "图片地址：/path/to/a.png、https://… 或 data:image/png;base64,…",
						},
					},
					"required": []string{"url"},
				}),
			},
			Attach: func(ctx context.Context, args json.RawMessage) (*llm.Block, string) {
				return attachFromArgs(ctx, llm.BlockImage, args)
			},
		})
	}

	if enabled[llm.BlockAudio] {
		out = append(out, ToolImpl{
			Def: llm.Tool{
				Name: "hear_audio",
				Description: "听一段音频（语音消息、录音、音乐片段）。参数传地址：本地文件路径、http(s) 链接或 data: URL。" +
					"支持 wav / mp3 / m4a / ogg / flac / webm。" +
					"调用成功后音频会进入你的上下文，你就能听到它。",
				Schema: schema(map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url": map[string]any{
							"type":        "string",
							"description": "音频地址：/path/to/a.mp3、https://… 或 data:audio/wav;base64,…",
						},
					},
					"required": []string{"url"},
				}),
			},
			Attach: func(ctx context.Context, args json.RawMessage) (*llm.Block, string) {
				return attachFromArgs(ctx, llm.BlockAudio, args)
			},
		})
	}

	if enabled[llm.BlockVideo] {
		out = append(out, ToolImpl{
			Def: llm.Tool{
				Name: "watch_video",
				Description: "看一段视频。参数传地址：本地文件路径或 http(s) 链接。" +
					"注意：只有真正支持视频输入的模型才能处理，模型不支持时你会拿到一段说明而不是画面。",
				Schema: schema(map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url": map[string]any{
							"type":        "string",
							"description": "视频地址：/path/to/a.mp4 或 https://…",
						},
					},
					"required": []string{"url"},
				}),
			},
			Attach: func(ctx context.Context, args json.RawMessage) (*llm.Block, string) {
				return attachFromArgs(ctx, llm.BlockVideo, args)
			},
		})
	}
	return out
}

func attachFromArgs(ctx context.Context, kind string, args json.RawMessage) (*llm.Block, string) {
	var a struct {
		URL   string `json:"url"`
		Path  string `json:"path"`
		Image string `json:"image"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, "参数解析失败：" + err.Error()
	}
	addr := a.URL
	if addr == "" {
		addr = a.Path
	}
	if addr == "" {
		addr = a.Image
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return loadMedia(ctx, kind, addr)
}

// 保证 net/http 在被其它适配器用到时不会变成未使用导入。
var _ = http.StatusOK
var _ = fmt.Sprintf
