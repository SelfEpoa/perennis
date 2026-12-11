package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// fetchTool 抓取网页正文。刻意做得保守：
//   - 只允许 http/https，禁止私有网段（SSRF 防护）
//   - 限流 12s，最多 2MB
//   - 去脚本/样式后再剥标签
func fetchTool(ctx context.Context, args json.RawMessage) (string, error) {
	var a struct {
		URL      string `json:"url"`
		MaxChars int    `json:"max_chars"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("参数解析失败: %w", err)
	}
	if a.MaxChars <= 0 || a.MaxChars > 20000 {
		a.MaxChars = 4000
	}
	u, err := url.Parse(strings.TrimSpace(a.URL))
	if err != nil {
		return "", fmt.Errorf("URL 非法: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("只支持 http/https")
	}
	if err := guardHost(u.Hostname()); err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; JarvisAgent/1.0)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.5")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("抓取失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("目标返回 %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("读取失败: %w", err)
	}
	ct := resp.Header.Get("Content-Type")
	text := string(raw)
	if strings.Contains(ct, "html") || strings.HasPrefix(strings.TrimSpace(text), "<") {
		text = htmlToText(text)
	}
	text = strings.Join(strings.Fields(text), " ")
	if rs := []rune(text); len(rs) > a.MaxChars {
		text = string(rs[:a.MaxChars]) + "…（已截断）"
	}
	if strings.TrimSpace(text) == "" {
		return "页面没有可提取的文本内容。", nil
	}
	return text, nil
}

func guardHost(host string) error {
	if host == "" {
		return fmt.Errorf("缺少主机名")
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("无法解析主机: %w", err)
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsUnspecified() || ip.IsMulticast() {
			return fmt.Errorf("出于安全考虑，不允许访问内网地址")
		}
	}
	return nil
}

var (
	reScript   = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	reStyle    = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	reNoscript = regexp.MustCompile(`(?is)<noscript[^>]*>.*?</noscript>`)
	reSvg      = regexp.MustCompile(`(?is)<svg[^>]*>.*?</svg>`)
	reComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	reBlock    = regexp.MustCompile(`(?i)</(p|div|section|article|li|tr|h[1-6]|br|blockquote|pre)>`)
	reTag      = regexp.MustCompile(`(?s)<[^>]*>`)
	reSpaces   = regexp.MustCompile(`[ \t\x0b\f\r]+`)
	reEnts     = map[string]string{
		"&nbsp;": " ", "&amp;": "&", "&lt;": "<", "&gt;": ">", "&quot;": `"`,
		"&#39;": "'", "&apos;": "'", "&mdash;": "—", "&ndash;": "–",
		"&hellip;": "…", "&middot;": "·", "&ldquo;": "“", "&rdquo;": "”",
	}
)

func htmlToText(s string) string {
	s = reScript.ReplaceAllString(s, " ")
	s = reStyle.ReplaceAllString(s, " ")
	s = reNoscript.ReplaceAllString(s, " ")
	s = reSvg.ReplaceAllString(s, " ")
	s = reComment.ReplaceAllString(s, " ")
	s = reBlock.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, " ")
	for k, v := range reEnts {
		s = strings.ReplaceAll(s, k, v)
	}
	s = htmlEntityNumeric(s)
	s = reSpaces.ReplaceAllString(s, " ")
	// 压缩过多空行
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := 0
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, ln)
	}
	return strings.Join(out, "\n")
}

var reNumericEnt = regexp.MustCompile(`&#(\d+);`)

func htmlEntityNumeric(s string) string {
	return reNumericEnt.ReplaceAllStringFunc(s, func(m string) string {
		var n int
		if _, err := fmt.Sscanf(m, "&#%d;", &n); err != nil {
			return m
		}
		if n <= 0 || n > 0x10FFFF {
			return m
		}
		return string(rune(n))
	})
}
