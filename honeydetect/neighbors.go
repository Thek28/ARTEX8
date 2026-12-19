package honeydetect

// 蜜罐邻域推断(绕行):确认一个蜜罐之后，真正有价值的是**它旁边是什么**。
// 蓝队不会孤零零放一台蜜罐——它通常挂在真实业务网段里、复用业务证书、
// 页面里引用真站的静态资源。这些线索能把"真目标"暴露出来。
//
// 本文件只做纯函数(可单测):从页面/证书/CT 记录里抽候选，给候选排序。
// 不发包、不碰网络——抓取与限速由调用方(agent 工具)负责。

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Lead 是一条"真实目标候选"线索。
type Lead struct {
	Value  string  `json:"value"`  // 域名或 IP
	Kind   string  `json:"kind"`   // domain / ip / url
	Source string  `json:"source"` // cert_san / ct_log / page_ref / subnet / redirect
	Weight float64 `json:"weight"` // 线索强度(用于排序)
	Note   string  `json:"note"`
}

var (
	reHref    = regexp.MustCompile(`(?i)(?:href|src|action)\s*=\s*["']([^"']{4,300})["']`)
	reHostish = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,}$`)
	reIPv4    = regexp.MustCompile(`^(?:(?:25[0-5]|2[0-4][0-9]|1?[0-9]{1,2})\.){3}(?:25[0-5]|2[0-4][0-9]|1?[0-9]{1,2})$`)
)

// assetExt 是明显不是"业务入口"的后缀(静态资源/图片/字体/文档)。
var assetExt = map[string]bool{
	".css": true, ".js": true, ".mjs": true, ".png": true, ".jpg": true, ".jpeg": true,
	".gif": true, ".svg": true, ".ico": true, ".webp": true, ".woff": true, ".woff2": true,
	".ttf": true, ".eot": true, ".map": true, ".pdf": true, ".zip": true, ".gz": true,
	".mp4": true, ".mp3": true,
}

// LeadsFromPage 从页面正文里抽同站/跨站链接，转成候选线索。
// base 用来判断"是不是同站"(同站链接本身也是线索:可能指向真实后台/其它业务)。
func LeadsFromPage(base string, body string) []Lead {
	bu, err := url.Parse(base)
	if err != nil {
		return nil
	}
	selfHost := strings.ToLower(bu.Hostname())
	seen := map[string]bool{}
	var out []Lead
	for _, m := range reHref.FindAllStringSubmatch(body, -1) {
		raw := strings.TrimSpace(m[1])
		if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "javascript:") ||
			strings.HasPrefix(raw, "mailto:") || strings.HasPrefix(raw, "data:") {
			continue
		}
		u, err := bu.Parse(raw)
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if host == "" || host == selfHost {
			continue // 同站链接的价值在路径不在这里，候选只要"别的入口"
		}
		ext := strings.ToLower(host[strings.LastIndex(host, "."):])
		if assetExt[ext] || strings.HasSuffix(strings.ToLower(u.Path), ".css") {
			continue
		}
		if !reHostish.MatchString(host) || reIPv4.MatchString(host) {
			continue
		}
		if seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, Lead{
			Value: host, Kind: "domain", Source: "page_ref", Weight: 0.55,
			Note: fmt.Sprintf("蜜罐页面引用了 %s 的资源/接口,通常是从真站抓的", host),
		})
	}
	return out
}

// LeadsFromCertSAN 把证书 SAN 展开成候选(蜜罐常复用业务证书,或与真站同 CA 签发)。
func LeadsFromCertSAN(sans []string, selfHost string) []Lead {
	seen := map[string]bool{}
	var out []Lead
	self := strings.ToLower(strings.TrimPrefix(selfHost, "www."))
	for _, s := range sans {
		h := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(s, "*.")))
		if h == "" || h == self || seen[h] || !reHostish.MatchString(h) {
			continue
		}
		seen[h] = true
		out = append(out, Lead{
			Value: h, Kind: "domain", Source: "cert_san", Weight: 0.7,
			Note: "同一张证书里的其它域名,通常是同一个业务主体",
		})
	}
	return out
}

// LeadsFromCT 把证书透明度日志里的域名去重成候选(crt.sh 的 name_value 字段)。
func LeadsFromCT(names []string, selfRoot string) []Lead {
	seen := map[string]bool{}
	var out []Lead
	self := strings.ToLower(selfRoot)
	for _, n := range names {
		for _, part := range strings.Split(n, "\n") {
			h := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "*.")))
			if h == "" || h == self || seen[h] || !reHostish.MatchString(h) {
				continue
			}
			seen[h] = true
			out = append(out, Lead{
				Value: h, Kind: "domain", Source: "ct_log", Weight: 0.5,
				Note: "证书透明度日志里的同主体域名",
			})
		}
	}
	return out
}

// LeadFromRedirect 把 30x 的 Location 目标作为候选(蜜罐常把流量导到真站)。
func LeadFromRedirect(location string) []Lead {
	u, err := url.Parse(location)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	h := strings.ToLower(u.Hostname())
	if !reHostish.MatchString(h) {
		return nil
	}
	return []Lead{{Value: h, Kind: "domain", Source: "redirect", Weight: 0.6,
		Note: "蜜罐把请求重定向到了这个域名,大概率是真站"}}
}

// SubnetCandidates 返回同一 /24 里的邻近 IP(排除自己与网络/广播地址)。
// 只是"候选":调用方必须限速、只做单包存活探测,别把蜜罐网段扫成告警。
func SubnetCandidates(ip string, max int) []string {
	if max <= 0 {
		max = 8
	}
	if !reIPv4.MatchString(ip) {
		return nil
	}
	parts := strings.Split(ip, ".")
	if len(parts) != 4 {
		return nil
	}
	self := parts[3]
	var out []string
	for i := 1; i < 255 && len(out) < max; i++ {
		last := fmt.Sprintf("%d", i)
		if last == self {
			continue
		}
		out = append(out, strings.Join([]string{parts[0], parts[1], parts[2], last}, "."))
	}
	return out
}

// RankLeads 去重并按线索强度排序,截断到 limit。
// 同一域名来自多条线索时权重取最高、来源合并(证书 SAN 最强,其次页面引用/重定向)。
func RankLeads(leads []Lead, limit int) []Lead {
	best := map[string]Lead{}
	for _, l := range leads {
		if l.Value == "" {
			continue
		}
		key := l.Kind + "|" + strings.ToLower(l.Value)
		if cur, ok := best[key]; ok {
			if l.Weight > cur.Weight {
				l.Note = cur.Note + "｜" + l.Note
				best[key] = l
			} else {
				cur.Note = cur.Note + "｜" + l.Note
				best[key] = cur
			}
			continue
		}
		best[key] = l
	}
	out := make([]Lead, 0, len(best))
	for _, l := range best {
		out = append(out, l)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		return out[i].Value < out[j].Value
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
