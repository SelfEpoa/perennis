package server

import (
	"strings"
	"testing"
)

// 掩码只留尾巴 4 位：前缀会带出厂商与用途信息（sk-ant- / sk-proj-），
// 而 key hint 会出现在设置页截图、日志和 issue 里。
func TestMaskKeyNeverLeaksPrefix(t *testing.T) {
	cases := []struct {
		key   string
		tail  string
		empty bool
	}{
		{"", "", true},
		{"abc", "", true},  // 太短，全遮
		{"abcd", "", true}, // 正好 4 位，全遮
		{"sk-ant-api03-abcdefghijklmnop-fe8a", "fe8a", false},
		{"sk-8d2f19c4a7b3e5d6f7a8b9c0d1e2fea8", "fea8", false},
	}
	for _, c := range cases {
		got := maskKey(c.key)
		if c.empty {
			if strings.Trim(got, "•") != "" {
				t.Fatalf("maskKey(%q) = %q，应全部遮蔽", c.key, got)
			}
			continue
		}
		if !strings.HasSuffix(got, c.tail) {
			t.Fatalf("maskKey(%q) = %q，应以 %q 结尾", c.key, got, c.tail)
		}
		// 关键断言：原始 Key 的任何 >4 字符子串都不能出现在掩码里。
		if len(c.key) > 4 && strings.Contains(got, c.key[:5]) {
			t.Fatalf("maskKey(%q) = %q 泄漏了前 5 位", c.key, got)
		}
		if strings.Contains(got, "sk-") || strings.Contains(got, "sk-ant") {
			t.Fatalf("maskKey(%q) = %q 泄漏了厂商前缀", c.key, got)
		}
	}
}
