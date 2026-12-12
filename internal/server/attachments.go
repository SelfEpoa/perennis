package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jarvis-agent/jarvis/internal/store"
)

// sanitizeAttachments 校验前端送来的附件元数据。
//
// 安全考虑：附件里的 Path 会被模型原样拿去调 see_image / hear_audio / watch_video，
// 如果不校验，任何人都可以构造一条 path=/etc/shadow 的消息让模型读出任意文件。
// 所以这里只接受落在 <data_dir>/uploads/ 之下的真实文件，其余一律清除 Path
// （保留名字/类型/大小，模型仍然知道用户发了个文件，只是拿不到内容）。
func sanitizeAttachments(dataDir string, in []store.Attachment) ([]store.Attachment, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > 16 {
		return nil, fmt.Errorf("一次最多附带 16 个文件")
	}
	root, err := filepath.Abs(filepath.Join(dataDir, "uploads"))
	if err != nil {
		return nil, err
	}
	out := make([]store.Attachment, 0, len(in))
	for _, a := range in {
		a.Name = trunc(strings.TrimSpace(a.Name), 200)
		a.Mime = trunc(strings.TrimSpace(a.Mime), 100)
		if a.Size < 0 {
			a.Size = 0
		}
		if a.Kind == "" {
			a.Kind = "file"
		}
		a.Path = validUploadPath(root, a.Path)
		// URL 必须是本服务自己的上传地址，否则模型可能被指到一个外部地址。
		if a.Path != "" && !strings.HasPrefix(a.URL, "/api/uploads/") {
			a.URL = "/api/uploads/" + filepath.Base(a.Path)
		}
		if a.Path == "" {
			a.URL = ""
		}
		out = append(out, a)
	}
	return out, nil
}

// validUploadPath 返回一个安全的绝对路径，或空串表示不可用。
func validUploadPath(root, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil {
		return ""
	}
	// 必须落在 uploads 内，且不能是 uploads 本身。
	if rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return ""
	}
	st, err := os.Stat(abs)
	if err != nil || st.IsDir() {
		return ""
	}
	return abs
}
