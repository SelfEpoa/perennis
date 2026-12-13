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

// 缺失的静态资源必须回 404，绝不能拿 index.html 冒充。
//
// 真实故障：部署新版本后浏览器还拿着旧 index.html，去请求已删除的旧 CSS；
// 服务端回 200 + HTML，浏览器把 HTML 当 CSS 解析 → 样式全丢，
// 页面结构还在但排版消失，看着像某个区域被压成一条线。
func TestMissingAssetReturns404NotHTML(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":               {Data: []byte("<html>app</html>")},
		"assets/index-new12345.js": {Data: []byte("ok")},
	}
	h := spaFS(fsys)

	get := func(path string) (int, string) {
		rec := &recorder{header: make(http.Header)}
		req, _ := http.NewRequest("GET", path, nil)
		h.ServeHTTP(rec, req)
		return rec.status, rec.body.String()
	}

	// 静态资源缺失 → 404，且 body 不能是 index.html
	code, body := get("/assets/index-OLDGONE.css")
	if code != 404 {
		t.Errorf("缺失 CSS 状态码 = %d，应为 404", code)
	}
	if body == "<html>app</html>" {
		t.Errorf("缺失 CSS 返回了 index.html 内容，浏览器会把它当样式解析")
	}
	code, _ = get("/assets/gone.js")
	if code != 404 {
		t.Errorf("缺失 JS 状态码 = %d，应为 404", code)
	}

	// 前端路由仍要回退到 index.html（这是 SPA 的核心行为）
	code, body = get("/some/route")
	if code != 200 || body != "<html>app</html>" {
		t.Errorf("前端路由应回退到 index.html，得到 %d %q", code, body)
	}

	// 存在的资源正常返回
	code, body = get("/assets/index-new12345.js")
	if code != 200 || body != "ok" {
		t.Errorf("存在的资源应正常返回，得到 %d %q", code, body)
	}
}

func TestShouldSPAFallback(t *testing.T) {
	cases := map[string]bool{
		"":                         true,  // 根路径
		"chat":                     true,  // 前端路由
		"memory/detail":            true,  // 前端路由
		"index.html":               true,  // 交给 FS 处理
		"assets/index-abc12345.js": false, // 静态资源
		"assets/index-old.css":     false,
		"favicon.ico":              false,
		"logo.png":                 false,
	}
	for p, want := range cases {
		if got := shouldSPAFallback(p); got != want {
			t.Errorf("shouldSPAFallback(%q) = %v，期望 %v", p, got, want)
		}
	}
}
