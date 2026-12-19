package server

// 静态代理池的 HTTP 入口。

import (
	"net/http"
	"strings"
	"time"

	pgdb "github.com/Autumn-27/artex/db"
)

// proxyPoolSetStatic 接收用户粘贴的静态代理清单，解析成节点并落库。
//
// 请求体：
//
//	{ "lines": "socks5://u:p@1.2.3.4:443\n5.6.7.8:8080|u2|p2",
//	  "scheme": "http",
//	  "upstream": "http://127.0.0.1:7892" }
//
// 返回里带 errors：解析失败的行会列出来（行号 + 原因），不静默丢弃。
func (s *Server) proxyPoolSetStatic(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		Lines    string `json:"lines"`
		Scheme   string `json:"scheme"`
		Upstream string `json:"upstream"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if strings.TrimSpace(body.Lines) == "" {
		writeErr(w, 400, "代理清单是空的")
		return
	}

	scheme := strings.ToLower(strings.TrimSpace(body.Scheme))
	if scheme == "" {
		scheme = "http"
	}
	if scheme != "http" && scheme != "https" && scheme != "socks5" {
		writeErr(w, 400, "协议只支持 http / https / socks5")
		return
	}

	nodes, parseErrs := parseStaticLines(body.Lines, scheme)
	if len(nodes) == 0 {
		msg := "没有解析出任何可用代理"
		if len(parseErrs) > 0 {
			msg += "：" + strings.Join(parseErrs, "；")
		}
		writeErr(w, 400, msg)
		return
	}

	// 前置代理也接受「账密模式」的写法（http://u:p@host:port），
	// 前端已经是 4 个字段拼好了再传过来。
	upstream := strings.TrimSpace(body.Upstream)
	if upstream != "" && buildUpstreamProxy(upstream) == nil {
		writeErr(w, 400, "前置代理地址不合法，需要 http://[user:pass@]host:port 或 socks5://…")
		return
	}

	p, _ := pg.GetProxyPool()
	if p == nil {
		p = &pgdb.ProxyPool{}
	}
	switching := poolKind(p) != pgdb.PoolKindStatic
	p.Kind = pgdb.PoolKindStatic
	p.Static = &pgdb.StaticConfig{Lines: body.Lines, Scheme: scheme, Upstream: upstream}
	// 合并而不是覆盖：网关节点留着当兜底。
	// buildMihomoConfig 会把 ST-* 编进 ARTEX-STATIC、其余编进 ARTEX-GATEWAY，
	// 顶层 fallback 静态优先、全挂了才切网关 —— 所以两类必须同时在 Nodes 里。
	p.Nodes = mergeStaticNodes(nodes, p.Nodes)
	resetBanRotate()
	p.Skipped = parseErrs
	p.LastError = ""
	p.LastFetchAt = time.Now()
	if switching {
		p.SubscriptionURL = ""
		p.ActiveName = ""
	}
	if err := pg.SaveProxyPool(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}

	if poolMgr.running {
		if err := s.startMihomo(p); err != nil {
			p.LastError = err.Error()
			_ = pg.SaveProxyPool(p)
			writeErr(w, 500, err.Error())
			return
		}
		invalidatePoolExit()
	}

	writeJSON(w, 200, map[string]any{
		"ok":     true,
		"count":  len(nodes),
		"nodes":  nodes,
		"errors": parseErrs,
	})
}
