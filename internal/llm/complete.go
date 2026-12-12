package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// CompleteJSON 发送一次非流式请求并解析为 JSON，带容错修复。
// 用于内心评估、记忆抽取等结构化任务。
func CompleteJSON(ctx context.Context, c Client, req Request, out any) error {
	req.JSONMode = true
	// ctx 直接传给 Stream：以前这里是起一个 goroutine 再 select，
	// 但请求本身并不受 ctx 控制（HTTP 层用的是 context.Background），
	// 于是 ctx 超时后这个 goroutine 还会一直跑到上游返回为止，
	// 白白占着连接和额度。
	resp, err := c.Stream(ctx, req, nil)
	if err != nil {
		return err
	}
	text := resp.Message.PlainText()
	raw := extractJSON(text)
	if raw == "" {
		return fmt.Errorf("模型未返回 JSON: %.200s", text)
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return fmt.Errorf("解析 JSON 失败: %w (原文: %.300s)", err, raw)
	}
	return nil
}

// CompleteText 发送一次请求（不流式），返回纯文本。
func CompleteText(ctx context.Context, c Client, req Request) (string, error) {
	resp, err := c.Stream(ctx, req, nil)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Message.PlainText()), nil
}

// extractJSON 从可能包含 markdown 围栏或前后缀说明的文本中提取 JSON 主体。
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// 去掉 ```json ... ``` 围栏
	if idx := strings.Index(s, "```"); idx >= 0 {
		rest := s[idx+3:]
		rest = strings.TrimPrefix(rest, "json")
		rest = strings.TrimPrefix(rest, "JSON")
		rest = strings.TrimLeft(rest, "\r\n ")
		if end := strings.Index(rest, "```"); end >= 0 {
			s = strings.TrimSpace(rest[:end])
		}
	}
	if json.Valid([]byte(s)) {
		return s
	}
	// 扫描第一个平衡的 {...} 或 [...]
	for _, pair := range [][2]byte{{'{', '}'}, {'[', ']'}} {
		start := strings.IndexByte(s, pair[0])
		if start < 0 {
			continue
		}
		depth := 0
		inStr := false
		esc := false
		for i := start; i < len(s); i++ {
			ch := s[i]
			if inStr {
				if esc {
					esc = false
				} else if ch == '\\' {
					esc = true
				} else if ch == '"' {
					inStr = false
				}
				continue
			}
			switch ch {
			case '"':
				inStr = true
			case pair[0]:
				depth++
			case pair[1]:
				depth--
				if depth == 0 {
					cand := s[start : i+1]
					if json.Valid([]byte(cand)) {
						return cand
					}
				}
			}
		}
	}
	return ""
}

// WithTimeout 便捷包装。
func WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}
