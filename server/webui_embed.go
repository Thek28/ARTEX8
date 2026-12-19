//go:build embedui

package server

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
)

// webuiDist holds the statically-exported frontend (built with
// `cd web && npm run build:static`, then copied into server/webui/dist). Compiled
// into the binary only when building with `-tags embedui`. The `all:` prefix is
// required so Next's `_next/` asset dir (leading underscore) is included.
//
//go:embed all:webui/dist
var webuiDist embed.FS

// 为什么要在内嵌静态服务里做 gzip：
//
// 前端首屏要拉约 1 MB（15 个 chunk，最大单个 224 KB JS + 299 KB CSS）。
// 原来 http.ServeFileFS 原样吐字节，跨境链路下首屏能拖十几秒 —— 用户反馈
// 「点一下半天才反应」就是这个。加 gzip 后实测 423 KB → 130 KB（压掉 69%）。
//
// 走 nginx 反代时这层用不上（nginx 自己会压），但很多人直连 8787，没有
// 反代就没有压缩，所以必须在进程内也做。
//
// 做法是启动时预压一次并缓存（前端总量 9.4 MB，压后约 3 MB，内存完全吃得下），
// 而不是每请求现压 —— 现压会把 CPU 打满，反而更卡。

// gzipMinBytes 以下的文件不值得压（gzip 头尾开销比收益大）。
const gzipMinBytes = 1024

// gzippedAsset 是一个资源的预压结果。
type gzippedAsset struct {
	data []byte
	etag string
}

var (
	gzOnce  sync.Once
	gzCache map[string]*gzippedAsset // key = 文件路径（如 "_next/static/chunks/x.js"）
)

// gzipEligible 判断这个扩展名压缩收益是否明显。
// 图片/字体（png/jpg/woff2）本身已压过，再 gzip 只涨体积，排除。
func gzipEligible(name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return false
	}
	switch strings.ToLower(name[i:]) {
	case ".js", ".mjs", ".css", ".html", ".json", ".svg", ".txt", ".xml", ".wasm", ".map":
		return true
	}
	return false
}

// buildGzipCache 遍历内嵌前端，把值得压的文件预压进内存。只跑一次。
func buildGzipCache(root fs.FS) {
	gzCache = make(map[string]*gzippedAsset, 320)
	_ = fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !gzipEligible(p) {
			return nil
		}
		raw, rerr := fs.ReadFile(root, p)
		if rerr != nil || len(raw) < gzipMinBytes {
			return nil
		}
		var buf bytes.Buffer
		buf.Grow(len(raw) / 3)
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		if _, werr := zw.Write(raw); werr != nil {
			return nil
		}
		if cerr := zw.Close(); cerr != nil {
			return nil
		}
		// 压完反而更大（极少见）就放弃，回落到原文
		if buf.Len() >= len(raw) {
			return nil
		}
		gzCache[p] = &gzippedAsset{data: buf.Bytes()}
		return nil
	})
}

// webuiHandler serves the embedded SPA. Public (no JWT) — auth is enforced
// client-side and on /api. Serves the exported per-route index.html files and
// falls back to index.html so client-side routing still resolves unknown paths.
func (s *Server) webuiHandler() http.Handler {
	root, err := fs.Sub(webuiDist, "webui/dist")
	if err != nil {
		panic(err)
	}
	// 首次进到这个 handler 时才构建压缩缓存（进程启动路径上少干点活）
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gzOnce.Do(func() { buildGzipCache(root) })

		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		// 1) exact file (assets: _next/*, favicon.ico, ...)
		// 2) route dir → <p>/index.html (trailingSlash export)
		// 3) <p>.html
		// 4) SPA 兜底 → index.html（交给客户端路由）
		for _, cand := range []string{p, p + "/index.html", p + ".html"} {
			setWebUICacheHeaders(w, cand)
			if serveFileIfExists(w, r, root, cand) {
				return
			}
		}
		setWebUICacheHeaders(w, "index.html")
		serveFileIfExists(w, r, root, "index.html")
	})
}

// setWebUICacheHeaders 给内嵌前端补缓存策略（embed.FS 的文件 ModTime 为零，
// http.ServeFileFS 既不发 Last-Modified 也不发 ETag，等于把缓存决策交给浏览器的
// 启发式缓存 —— 后果是 HTML 可能长期不更新，重建前端后用户仍加载旧文档）。
//
//   - _next/static/**：文件名带内容哈希 → 长缓存 + immutable
//   - 其余（HTML、favicon、icon.png…）：no-cache，每次带条件请求回源校验，
//     保证升级后立刻拿到新外壳
func setWebUICacheHeaders(w http.ResponseWriter, name string) {
	if strings.HasPrefix(name, "_next/static/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
}

// serveFileIfExists serves name from fsys when it exists as a regular file.
//
// 优先走预压缓存：客户端接受 gzip 且这个文件在缓存里，就直接写压缩后的字节。
// 否则回落到 http.ServeFileFS 原样输出。无论走哪条都带 Vary，避免中间层缓存
// 把压缩版发给不支持的客户端。
func serveFileIfExists(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	st, statErr := f.Stat()
	_ = f.Close()
	if statErr != nil || st.IsDir() {
		return false
	}

	w.Header().Add("Vary", "Accept-Encoding")

	if acceptsGzip(r) {
		if gz := gzCache[name]; gz != nil {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", contentTypeOf(name))
			w.Header().Set("Content-Length", itoaLen(len(gz.data)))
			if r.Method == http.MethodHead {
				return true
			}
			_, _ = w.Write(gz.data)
			return true
		}
	}

	http.ServeFileFS(w, r, fsys, name)
	return true
}

// acceptsGzip 判断客户端是否接受 gzip。
func acceptsGzip(r *http.Request) bool {
	ae := r.Header.Get("Accept-Encoding")
	return strings.Contains(ae, "gzip") || strings.Contains(ae, "*")
}

// contentTypeOf 按扩展名给 Content-Type（http.ServeFileFS 会自动推断，
// 但我们自己写字节时得手动设）。
func contentTypeOf(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return "application/octet-stream"
	}
	switch strings.ToLower(name[i:]) {
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".json":
		return "application/json"
	case ".svg":
		return "image/svg+xml"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".xml":
		return "application/xml"
	case ".wasm":
		return "application/wasm"
	case ".map":
		return "application/json"
	}
	return "application/octet-stream"
}

// itoaLen 把小整数转成字符串（避免引入 strconv）。
func itoaLen(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
