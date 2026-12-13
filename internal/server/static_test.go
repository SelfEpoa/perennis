package server

import (
	"net/http"
	"testing"
	"testing/fstest"
)

// index.html 绝不能被浏览器启发式缓存：它写着当前该加载哪个 hash 的资源名。
// 一旦缓存住，部署新版本后浏览器仍去引用已删除的旧 assets，
// 表现就是「重启了但界面还是老样子」——这是真实发生过的故障。
func TestIndexHTMLIsNeverCached(t *testing.T) {
	h := make(http.Header)
	setStaticCacheHeaders(h, "index.html")
	if got := h.Get("Cache-Control"); got != "no-cache, must-revalidate" {
		t.Fatalf("index.html 的 Cache-Control = %q，必须每次回源", got)
	}
}

// 带内容 hash 的资源可以永久缓存：内容变了文件名就变了。
func TestHashedAssetsAreImmutable(t *testing.T) {
	for _, name := range []string{
		"assets/index-CMe-jFIX.js",
		"assets/index-xmH-YSB7.css",
		"assets/xlsx-CVny20fG.js",
	} {
		h := make(http.Header)
		setStaticCacheHeaders(h, name)
		if got := h.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Errorf("%s 的 Cache-Control = %q，带 hash 应可长期缓存", name, got)
		}
	}
}

// 判断必须偏保守：认不出 hash 就退回 no-cache，只损失一点缓存，
// 绝不能把 index.html 误判成可缓存。
func TestHasContentHashIsConservative(t *testing.T) {
	yes := []string{"index-CMe-jFIX.js", "xlsx-CVny20fG.js", "assets/vendor-12345678.css"}
	no := []string{"index.html", "favicon.ico", "logo.png", "app.js", "a-b.js", "assets/nothash.js"}
	for _, n := range yes {
		if !hasContentHash(n) {
			t.Errorf("hasContentHash(%q) = false，应识别为带 hash", n)
		}
	}
	for _, n := range no {
		if hasContentHash(n) {
			t.Errorf("hasContentHash(%q) = true，这是危险的误判", n)
		}
	}
}

// 端到端：SPA handler 对 / 与未知路径都要带 no-cache，且未知路径回退到 index。
func TestSPAFallbackSetsNoCache(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":               {Data: []byte("<html>app</html>")},
		"assets/index-abc12345.js": {Data: []byte("console.log(1)")},
	}
	h := spaFS(fsys)

	check := func(path, wantCC string, wantBody string) {
		rec := &recorder{header: make(http.Header)}
		req, _ := http.NewRequest("GET", path, nil)
		h.ServeHTTP(rec, req)
		if got := rec.header.Get("Cache-Control"); got != wantCC {
			t.Errorf("%s Cache-Control = %q，期望 %q", path, got, wantCC)
		}
		if wantBody != "" && rec.body.String() != wantBody {
			t.Errorf("%s body = %q，期望 %q", path, rec.body.String(), wantBody)
		}
	}
	// / 与未知路径都回退到 index.html，都必须 no-cache
	check("/", "no-cache, must-revalidate", "<html>app</html>")
	check("/some/spa/route", "no-cache, must-revalidate", "<html>app</html>")
	// 带 hash 的资源可以长缓存
	check("/assets/index-abc12345.js", "public, max-age=31536000, immutable", "console.log(1)")
}
