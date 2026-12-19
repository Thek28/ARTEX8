package server

// nuclei 模板库的统计接口。
//
// 为什么需要：模板库是 14035 个 yaml、84MB 的外部数据，界面上原本完全
// 看不到 —— 用户只知道「装了 nuclei」，不知道模板在不在、有多少、属哪类。
// 出问题时（模板没配、目录丢了）也没法从界面判断。
//
// 这个接口扫一遍目录给个摘要，结果缓存 60 秒：14k 文件的 walk 不值得
// 每次开页面都跑。

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type nucleiTemplateStats struct {
	// Ready 三态：ok / unconfigured / missing
	Ready      string            `json:"ready"`
	Total      int               `json:"total"`
	Bytes      int64             `json:"bytes"`
	Dir        string            `json:"dir"`
	ConfigPath string            `json:"config_path"`
	ConfigOK   bool              `json:"config_ok"`
	UpdatedAt  string            `json:"updated_at"`
	Groups     []nucleiGroupStat `json:"groups"`
	ScannedAt  string            `json:"scanned_at"`
}

type nucleiGroupStat struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

var (
	nucleiStatMu       sync.Mutex
	nucleiStatCache    *nucleiTemplateStats
	nucleiStatCachedAt time.Time
)

const nucleiStatTTL = 60 * time.Second

// nucleiTemplateStatsHandler 返回模板库摘要。缓存 60 秒。
func (s *Server) nucleiTemplateStatsHandler(w http.ResponseWriter, r *http.Request) {
	nucleiStatMu.Lock()
	if nucleiStatCache != nil && time.Since(nucleiStatCachedAt) < nucleiStatTTL {
		out := *nucleiStatCache
		nucleiStatMu.Unlock()
		writeJSON(w, 200, out)
		return
	}
	nucleiStatMu.Unlock()

	// dataDir 是 <包根>/data，父目录就是包根（nuclei-templates 在那里）
	base := filepath.Dir(s.dataDir)
	if base == "" || base == "." {
		base = s.dataDir
	}
	st := scanNucleiTemplates(base)

	nucleiStatMu.Lock()
	nucleiStatCache = &st
	nucleiStatCachedAt = time.Now()
	nucleiStatMu.Unlock()

	writeJSON(w, 200, st)
}

// scanNucleiTemplates 走一遍模板目录，按顶层分类聚合。
//
// 只统计到「第二层目录」（如 http/cves、network），再深就没意义了 ——
// http/cves/2021、http/cves/2024 这种按年份分的子目录不该各占一行。
func scanNucleiTemplates(baseDir string) nucleiTemplateStats {
	st := nucleiTemplateStats{Ready: "missing"}

	// 两级查找：exe 同目录 → 上一级（发布包布局把模板放在 <包根>/，
	// 而 artex.exe 在 <包根>/app/）。跟 ensureNucleiConfig 保持同一套规则。
	dir := filepath.Join(baseDir, "nuclei-templates")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		alt := filepath.Join(filepath.Dir(baseDir), "nuclei-templates")
		if info2, err2 := os.Stat(alt); err2 == nil && info2.IsDir() {
			dir = alt
		} else {
			return st
		}
	}
	st.Dir = dir

	groups := map[string]int{}
	var total int
	var bytes int64
	var newest time.Time

	// 只 walk 两层，第三层起不重复数
	entries, err := os.ReadDir(dir)
	if err != nil {
		return st
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		top := e.Name()
		sub, err := os.ReadDir(filepath.Join(dir, top))
		if err != nil {
			continue
		}
		for _, se := range sub {
			var walkRoot string
			var group string
			if se.IsDir() {
				walkRoot = filepath.Join(dir, top, se.Name())
				group = top + "/" + se.Name()
			} else {
				// 顶层目录下直接放模板文件（如 network/*.yaml）
				walkRoot = ""
				group = top
			}
			if walkRoot == "" {
				if isYAML(se.Name()) {
					groups[group]++
					total++
					if fi, err := se.Info(); err == nil {
						bytes += fi.Size()
						if fi.ModTime().After(newest) {
							newest = fi.ModTime()
						}
					}
				}
				continue
			}
			_ = filepath.Walk(walkRoot, func(p string, fi os.FileInfo, err error) error {
				if err != nil || fi == nil || fi.IsDir() {
					return nil
				}
				if !isYAML(fi.Name()) {
					return nil
				}
				groups[group]++
				total++
				bytes += fi.Size()
				if fi.ModTime().After(newest) {
					newest = fi.ModTime()
				}
				return nil
			})
		}
	}

	st.Total = total
	st.Bytes = bytes
	if !newest.IsZero() {
		st.UpdatedAt = newest.Format("2006-01-02")
	}
	st.ScannedAt = time.Now().Format(time.RFC3339)

	// 只留数量前 12 的分类，倒序
	type kv struct {
		k string
		v int
	}
	var arr []kv
	for k, v := range groups {
		arr = append(arr, kv{k, v})
	}
	sort.Slice(arr, func(i, j int) bool {
		if arr[i].v != arr[j].v {
			return arr[i].v > arr[j].v
		}
		return arr[i].k < arr[j].k
	})
	for i, x := range arr {
		if i >= 12 {
			break
		}
		st.Groups = append(st.Groups, nucleiGroupStat{Name: x.k, Count: x.v})
	}

	// config 有没有指向它
	st.ConfigPath, st.ConfigOK = checkNucleiConfigPointsAt(dir)
	switch {
	case total == 0:
		st.Ready = "missing"
	case st.ConfigOK:
		st.Ready = "ok"
	default:
		st.Ready = "unconfigured"
	}
	return st
}

func isYAML(name string) bool {
	l := strings.ToLower(name)
	return strings.HasSuffix(l, ".yaml") || strings.HasSuffix(l, ".yml")
}

// checkNucleiConfigPointsAt 读 ~/.config/nuclei/config.yaml，看 templates
// 里有没有指到 dir。逻辑和 cmd/artex/nuclei_config.go 的 configPointsAt
// 一致，但那边是 main 包，跨包不复用（就十几行）。
func checkNucleiConfigPointsAt(dir string) (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		// systemd 起服务时默认不带 HOME，os.UserHomeDir() 会返回空 —— 那样就永远
		// 找不到 ~/.config/nuclei/config.yaml，模板库状态卡在 unconfigured。
		// 服务通常以 root 跑，兜底到 /root，再去 /root/.config/nuclei 找。
		if os.Geteuid() == 0 {
			home = "/root"
		} else {
			return "", false
		}
	}
	cfgPath := filepath.Join(home, ".config", "nuclei", "config.yaml")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return cfgPath, false
	}
	want := strings.ToLower(strings.ReplaceAll(dir, "\\", "/"))
	for _, line := range strings.Split(string(raw), "\n") {
		l := strings.TrimSpace(line)
		if !strings.HasPrefix(l, "- ") {
			continue
		}
		v := strings.Trim(strings.TrimSpace(strings.TrimPrefix(l, "- ")), `"'`)
		v = strings.ToLower(strings.ReplaceAll(v, "\\", "/"))
		if v == want {
			return cfgPath, true
		}
	}
	return cfgPath, false
}
