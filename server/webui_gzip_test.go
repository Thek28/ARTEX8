//go:build embedui

package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// TestGzipEligible 压缩白名单：文本类要压，已压过的二进制不要压。
func TestGzipEligible(t *testing.T) {
	yes := []string{"a.js", "a.mjs", "a.css", "a.html", "a.json", "a.svg", "a.txt", "a.xml", "a.wasm", "x/_next/static/chunks/a.js"}
	no := []string{"a.png", "a.jpg", "a.woff2", "a.woff", "a.ico", "a.gz", "noext"}
	for _, n := range yes {
		if !gzipEligible(n) {
			t.Errorf("gzipEligible(%q) = false, want true", n)
		}
	}
	for _, n := range no {
		if gzipEligible(n) {
			t.Errorf("gzipEligible(%q) = true, want false", n)
		}
	}
}

// TestGzipCacheAndServe 验证预压缓存真的被用上：
//   - 请求带 Accept-Encoding: gzip → 返回压缩字节，且能解开还原原文
//   - 不带的 → 原文
//   - 都要带 Vary: Accept-Encoding
func TestGzipCacheAndServe(t *testing.T) {
	// 造一个够大的 js（gzipMinBytes 以上）和一个小文件
	big := bytes.Repeat([]byte("console.log('hello world');\n"), 200) // ~5.6 KB
	fsys := fstest.MapFS{
		"app.js":     &fstest.MapFile{Data: big},
		"small.txt":  &fstest.MapFile{Data: []byte("hi")}, // 小于阈值，不该进缓存
		"index.html": &fstest.MapFile{Data: []byte("<html></html>")},
	}

	// 重建缓存（测试里不走 sync.Once）
	gzCache = nil
	buildGzipCache(fsys)
	if gzCache["app.js"] == nil {
		t.Fatalf("app.js 应该进压缩缓存")
	}
	if gzCache["small.txt"] != nil {
		t.Errorf("small.txt 小于 %d 字节，不该进缓存", gzipMinBytes)
	}
	if got := len(gzCache["app.js"].data); got >= len(big) {
		t.Errorf("压缩后 %d 字节，不该 >= 原文 %d", got, len(big))
	}

	// ① 带 gzip
	req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	rec := httptest.NewRecorder()
	if !serveFileIfExists(rec, req, fsys, "app.js") {
		t.Fatal("serveFileIfExists 应返回 true")
	}
	res := rec.Result()
	if got := res.Header.Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", got)
	}
	if got := res.Header.Get("Vary"); got != "Accept-Encoding" {
		t.Errorf("Vary = %q, want Accept-Encoding", got)
	}
	if ct := res.Header.Get("Content-Type"); ct == "" || ct[:len("application/javascript")] != "application/javascript" {
		t.Errorf("Content-Type = %q, 应该是 application/javascript", ct)
	}
	zr, err := gzip.NewReader(res.Body)
	if err != nil {
		t.Fatalf("响应不是合法 gzip: %v", err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("解压失败: %v", err)
	}
	if !bytes.Equal(plain, big) {
		t.Errorf("解压后内容和原文不一致（%d vs %d 字节）", len(plain), len(big))
	}

	// ② 不带 gzip → 原文
	req2 := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	rec2 := httptest.NewRecorder()
	serveFileIfExists(rec2, req2, fsys, "app.js")
	res2 := rec2.Result()
	if got := res2.Header.Get("Content-Encoding"); got != "" {
		t.Errorf("不请求 gzip 时不该设 Content-Encoding，得到 %q", got)
	}
	body2, _ := io.ReadAll(res2.Body)
	if !bytes.Equal(body2, big) {
		t.Errorf("未压缩路径内容和原文不一致")
	}

	// ③ 小文件即使请求 gzip 也走原文（没进缓存）
	req3 := httptest.NewRequest(http.MethodGet, "/small.txt", nil)
	req3.Header.Set("Accept-Encoding", "gzip")
	rec3 := httptest.NewRecorder()
	serveFileIfExists(rec3, req3, fsys, "small.txt")
	if got := rec3.Result().Header.Get("Content-Encoding"); got != "" {
		t.Errorf("小于阈值的文件不该压缩，得到 Content-Encoding=%q", got)
	}

	// ④ 不存在的文件 → false
	rec4 := httptest.NewRecorder()
	if serveFileIfExists(rec4, httptest.NewRequest(http.MethodGet, "/nope.js", nil), fsys, "nope.js") {
		t.Error("不存在的文件应返回 false")
	}
}

// TestAcceptsGzip 各种 Accept-Encoding 写法。
func TestAcceptsGzip(t *testing.T) {
	cases := map[string]bool{
		"gzip":              true,
		"gzip, deflate, br": true,
		"*":                 true,
		"br":                false,
		"identity":          false,
		"":                  false,
		"deflate":           false,
		"gzip;q=0, deflate": true, // 简化处理，见到 gzip 就压
	}
	for ae, want := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if ae != "" {
			r.Header.Set("Accept-Encoding", ae)
		}
		if got := acceptsGzip(r); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", ae, got, want)
		}
	}
}

// TestContentTypeOf 常见扩展名的 MIME。
func TestContentTypeOf(t *testing.T) {
	cases := map[string]string{
		"a.js":         "application/javascript; charset=utf-8",
		"a.css":        "text/css; charset=utf-8",
		"a.html":       "text/html; charset=utf-8",
		"a.json":       "application/json",
		"a.svg":        "image/svg+xml",
		"a.wasm":       "application/wasm",
		"a.unknownext": "application/octet-stream",
	}
	for n, want := range cases {
		if got := contentTypeOf(n); got != want {
			t.Errorf("contentTypeOf(%q) = %q, want %q", n, got, want)
		}
	}
}
