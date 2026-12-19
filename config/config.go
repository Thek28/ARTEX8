// Package config loads runtime configuration from a JSON file, with environment
// variables taking precedence. Currently it carries the PostgreSQL connection.
package config

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Database is the PostgreSQL connection config. Either set DSN directly, or set
// the component fields and a DSN is assembled from them.
type Database struct {
	DSN      string `json:"dsn"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	DBName   string `json:"dbname"`
	SSLMode  string `json:"sslmode"`
}

// Config is the on-disk config file shape.
type Config struct {
	Database Database `json:"database"`
	SkillDir string   `json:"skill_dir"`
	// KnowledgeDir points at the cross-target knowledge base home (the directory
	// containing knowledge.db + pocs/, i.e. the DSH redteam home). Empty =
	// feature disabled.
	KnowledgeDir string `json:"knowledge_dir"`
	// LicenseKey 是启动授权码（发布包分发用）。空 = 未授权，程序拒绝启动。
	// 见 licensing 包：由分发者的 licgen 工具签发，按客户/到期日绑定。
	LicenseKey      string `json:"license_key"`
	CallbackAddr    string `json:"callback_addr"`
	TunnelPortRange string `json:"tunnel_port_range"` // 隧道端口池 "min-max"(期 3a)
	// TaskProxyPortRange 是按任务 MITM 实例(期 3b)的端口池 "min-max",
	// 默认 21100-21199,与隧道池(20000-21000)错开。
	TaskProxyPortRange string `json:"task_proxy_port_range"`
	// AllowLAN 决定 HTTP 服务是否监听所有网卡（局域网可访问）。
	//
	// false（默认）= 只监听 127.0.0.1，只有本机能访问。
	// true          = 监听 0.0.0.0，同网段设备用 http://<本机IP>:8787 就能打开。
	//
	// 为什么放配置文件而不是环境变量：面板上要有开关，改了要持久化到下次启动。
	// 监听地址不能热改（Go 的 listener 绑死一个地址），所以面板保存后需要重启。
	AllowLAN bool `json:"allow_lan,omitempty"`
}

// BaseDir is the directory that anchors all runtime artifacts (config.json and
// the data/ store). It is the directory the running binary lives in, so a
// distributed executable keeps its files next to itself on any OS (Windows,
// Linux, …) regardless of the working directory it is launched from.
//
// When launched via `go run`, the binary is throwaway: it sits either in a temp
// build dir (cache miss → fresh link) OR straight inside the Go build cache
// (cache hit → run from $GOCACHE/.../...-d). We detect both and fall back to the
// current working directory so dev artifacts (data/, transcripts) and config
// resolve against the project dir, not the throwaway binary's location.
func BaseDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	dir := filepath.Dir(exe)
	if isGoRunDir(dir) {
		return "." // throwaway `go run` binary → use CWD
	}
	return dir
}

// isGoRunDir reports whether dir is where `go run` parked its executable: under
// the system temp dir (cache miss), or anywhere inside a Go build cache
// (…/go-build/…, the cache-hit case — NOT under os.TempDir(), which is why the
// old temp-only check failed intermittently). In both cases the binary is
// throwaway, so config/data must resolve against the CWD.
func isGoRunDir(dir string) bool {
	if tmp := os.TempDir(); tmp != "" {
		if rel, err := filepath.Rel(tmp, dir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	for _, seg := range strings.Split(filepath.ToSlash(dir), "/") {
		if seg == "go-build" {
			return true
		}
	}
	return false
}

// Path returns the config file path. Resolution order:
//  1. env ARTEX_CONFIG (explicit override)
//  2. ./config.json in the current working directory (running from the project
//     dir — robust no matter where `go run` placed the temp/cached binary)
//  3. config.json next to the executable (a distributed binary keeps it beside)
//
// The first existing file wins. If none exist, the CWD path is returned so the
// "not found" message points at the project dir the user most likely expected.
func Path() string {
	if v := strings.TrimSpace(os.Getenv("ARTEX_CONFIG")); v != "" {
		return v
	}
	var candidates []string
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, "config.json"))
	}
	candidates = append(candidates, filepath.Join(BaseDir(), "config.json"))
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return candidates[0]
}

// Load reads and parses the config file. A missing/unreadable file yields a zero
// Config (so callers fall back to defaults) rather than an error.
func Load() Config {
	var c Config
	b, err := os.ReadFile(Path())
	if err != nil {
		return c
	}
	_ = json.Unmarshal(b, &c)
	return c
}

// SaveAllowLAN 只更新 config.json 里的 allow_lan，其余字段原样保留。
//
// 为什么不整份重写：文件里有数据库密码、license_key 这类敏感且用户可能手改过的
// 字段，整份序列化回去会抹掉未知字段（用户加的、或更新版本才认识的新字段）。
// 这里读原文、只动一个键、写回。
func SaveAllowLAN(allow bool) error {
	p := Path()
	raw := map[string]json.RawMessage{}
	if b, err := os.ReadFile(p); err == nil {
		if err := json.Unmarshal(b, &raw); err != nil {
			// 文件在但解析不了：不能贸然覆盖，否则用户配置就没了
			return fmt.Errorf("config.json 解析失败，已放弃写入（避免覆盖原文件）: %w", err)
		}
	}
	v, _ := json.Marshal(allow)
	raw["allow_lan"] = v
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	return os.WriteFile(p, out, 0o600) // 0600：文件里有数据库密码
}

// SkillDir returns the skill root directory with precedence:
//
//	env ARTEX_SKILL_DIR  >  config file (skill_dir)  >  BaseDir()/skills
//
// The directory is created if it does not exist.
func SkillDir() string {
	var d string
	if v := strings.TrimSpace(os.Getenv("ARTEX_SKILL_DIR")); v != "" {
		d = v
	} else if v := strings.TrimSpace(Load().SkillDir); v != "" {
		d = v
	} else {
		d = filepath.Join(BaseDir(), "skills")
	}
	_ = os.MkdirAll(d, 0o755)
	return d
}

// KnowledgeDir returns the cross-target knowledge base home with precedence:
//
//	env ARTEX_KB_DIR  >  config file (knowledge_dir)  >  ~/.dsh/redteam (when it
//	already contains knowledge.db)
//
// Returns "" when nothing resolves — the knowledge base simply stays disabled.
func KnowledgeDir() string {
	if v := strings.TrimSpace(os.Getenv("ARTEX_KB_DIR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(Load().KnowledgeDir); v != "" {
		return v
	}
	// 包内自带知识库：<包根>/redteam/knowledge.db（发布包、源码包都是这个布局）。
	// 新装的机器没配 config.json 时直接用它，免得第一次启动看到的是空知识库。
	if base := BaseDir(); base != "" {
		d := filepath.Join(base, "redteam")
		if _, err := os.Stat(filepath.Join(d, "knowledge.db")); err == nil {
			return d
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		d := filepath.Join(home, ".dsh", "redteam")
		if _, err := os.Stat(filepath.Join(d, "knowledge.db")); err == nil {
			return d
		}
	}
	return ""
}

// PostgresDSN resolves the connection string with precedence:
//
//	env ARTEX_PG_DSN  >  config file (database.dsn, or assembled from fields)
//
// There is NO built-in fallback: when neither source supplies a database config,
// it returns an error naming the config path it inspected, so startup fails loudly
// instead of silently connecting to a wrong default. source describes where the
// DSN came from (for startup logging).
func PostgresDSN() (dsn, source string, err error) {
	if v := strings.TrimSpace(os.Getenv("ARTEX_PG_DSN")); v != "" {
		return v, "环境变量 ARTEX_PG_DSN", nil
	}
	db := Load().Database
	if d := strings.TrimSpace(db.DSN); d != "" {
		return d, "配置文件 " + Path() + " (database.dsn)", nil
	}
	if db.Host != "" || db.DBName != "" || db.User != "" {
		return db.buildDSN(), "配置文件 " + Path() + " (database 字段)", nil
	}
	return "", "", fmt.Errorf("未找到数据库配置：环境变量 ARTEX_PG_DSN 未设置，且配置文件 %s 未提供 database（dsn 或 host/user/dbname）。请创建该配置文件或设置环境变量后重试", Path())
}

func (d Database) buildDSN() string {
	host := d.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := d.Port
	if port == 0 {
		port = 5432
	}
	ssl := d.SSLMode
	if ssl == "" {
		ssl = "disable"
	}
	u := url.URL{
		Scheme: "postgres",
		Host:   host + ":" + strconv.Itoa(port),
		Path:   "/" + d.DBName,
	}
	if d.User != "" {
		if d.Password != "" {
			u.User = url.UserPassword(d.User, d.Password)
		} else {
			u.User = url.User(d.User)
		}
	}
	u.RawQuery = url.Values{"sslmode": {ssl}}.Encode()
	return u.String()
}

// CallbackAddr resolves the platform callback address with precedence:
//
//	env ARTEX_CALLBACK_ADDR  >  config file (callback_addr)  >  自动探测本机局域网 IP
//
// 反弹 shell / 隧道(内网渗透期 3/5)回连平台时用;期 1a(立足点)仅落配置,
// 未设置时启动给提示,不阻断。
//
// 为什么要有"自动"这一档：config 里写死的 IP 换个网段就废（笔记本从家里 WiFi
// 换到公司网、或者 DHCP 重新分配），而回连地址错了的表现是"目标连不上平台"，
// 排查起来极难定位。所以 callback_addr 留空或写成 "auto" 时按当前网卡现取：
//
//	① 先按默认路由探一次（UDP dial 不发包，只借内核选路拿到出口地址）；
//	② 拿不到再退化成"第一个非回环、非虚拟的私有 IPv4"。
//
// 显式写了具体 IP 的仍然尊重（有些场景要指到公网或 NAT 后的地址）。
func CallbackAddr() string {
	if v := strings.TrimSpace(os.Getenv("ARTEX_CALLBACK_ADDR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(Load().CallbackAddr); v != "" && !strings.EqualFold(v, "auto") {
		return v
	}
	return DetectLANAddr()
}

// DetectLANAddr 返回本机当前局域网出口地址（拿不到时返回空串）。
//
// 结果缓存 10 秒：一次任务里会被调很多次（每张 payload 卡都要 host），
// 但换网时又不该长期用旧值。
func DetectLANAddr() string {
	lanAddrMu.Lock()
	defer lanAddrMu.Unlock()
	if lanAddrCache != "" && time.Since(lanAddrAt) < 10*time.Second {
		return lanAddrCache
	}
	ip := detectLANAddrUncached()
	lanAddrCache, lanAddrAt = ip, time.Now()
	return ip
}

var (
	lanAddrMu    sync.Mutex
	lanAddrCache string
	lanAddrAt    time.Time
)

func detectLANAddrUncached() string {
	// 打分而不是"第一个非回环地址"：这台机器上同时挂着 WLAN、VMware、Clash TUN(Meta)，
	// 而 TUN 网卡（198.18.0.0/15）是默认路由出口 —— 直接取默认路由会拿到 198.18.0.1，
	// 那是本机内部地址，目标永远回连不上。
	//
	// 评分：物理网卡的私有地址最好；虚拟网卡（VMware/Hyper-V/TUN/Tailscale）只作兜底；
	// 198.18/15（Clash 等 TUN 用的 benchmark 段）与链路本地地址直接排除。
	type cand struct {
		ip    string
		score int
	}
	var best cand
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(ifc.Name)
		virtual := strings.Contains(name, "vmnet") || strings.Contains(name, "vbox") ||
			strings.Contains(name, "docker") || strings.Contains(name, "vethernet") ||
			strings.Contains(name, "hyper-v") || strings.Contains(name, "tap") ||
			strings.Contains(name, "tun") || strings.Contains(name, "tailscale") ||
			strings.Contains(name, "wintun") || strings.Contains(name, "meta") ||
			strings.Contains(name, "loopback")
		physical := strings.Contains(name, "wlan") || strings.Contains(name, "wi-fi") ||
			strings.Contains(name, "wifi") || strings.Contains(name, "ethernet") ||
			strings.Contains(name, "以太网") || strings.Contains(name, "无线")

		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			// Clash / mihomo 的 TUN 固定用 198.18.0.0/15 做透明代理段，排除。
			if ip[0] == 198 && (ip[1] == 18 || ip[1] == 19) {
				continue
			}
			if !ip.IsPrivate() {
				continue // 公网地址（如直连 VPS 那张网卡）不当回连地址
			}
			score := 1
			if !virtual {
				score = 2
			}
			if physical && !virtual {
				score = 3
			}
			if score > best.score {
				best = cand{ip.String(), score}
			}
		}
	}
	if best.ip != "" {
		return best.ip
	}
	// 全都不合格时，再退回默认路由出口（至少是个能出网的地址）
	if conn, err := net.Dial("udp", "8.8.8.8:53"); err == nil {
		addr := conn.LocalAddr().(*net.UDPAddr)
		_ = conn.Close()
		if ip := addr.IP; ip != nil && !ip.IsLoopback() && ip.To4() != nil {
			return ip.String()
		}
	}
	return ""
}

// TunnelPortRange resolves the tunnel port pool ("min-max") with precedence:
//
//	env ARTEX_TUNNEL_PORT_RANGE  >  config file (tunnel_port_range)  >  "20000-21000"
//
// 多层代理隧道（内网渗透期 3a）平台侧监听端口都从该池分配；合法性由
// tunnel.ParsePortRange 校验。
func TunnelPortRange() string {
	if v := strings.TrimSpace(os.Getenv("ARTEX_TUNNEL_PORT_RANGE")); v != "" {
		return v
	}
	if v := strings.TrimSpace(Load().TunnelPortRange); v != "" {
		return v
	}
	return "20000-21000"
}

// TaskProxyEnabled reports whether per-task MITM instances (期 3b) are on.
// Default on; env ARTEX_TASK_PROXY=off/0/false disables (worker traffic then
// keeps using the single global recording proxy).
func TaskProxyEnabled() bool {
	v := strings.TrimSpace(os.Getenv("ARTEX_TASK_PROXY"))
	return !(strings.EqualFold(v, "off") || v == "0" || strings.EqualFold(v, "false"))
}

// TaskProxyPortRange resolves the per-task MITM port pool ("min-max") with
// precedence:
//
//	env ARTEX_TASK_PROXY_PORT_RANGE  >  config file (task_proxy_port_range)  >  "21100-21199"
//
// 按任务懒建的 MITM 实例(期 3b)监听端口从该池分配;与隧道池错开,合法性由
// tunnel.ParsePortRange 校验。
func TaskProxyPortRange() string {
	if v := strings.TrimSpace(os.Getenv("ARTEX_TASK_PROXY_PORT_RANGE")); v != "" {
		return v
	}
	if v := strings.TrimSpace(Load().TaskProxyPortRange); v != "" {
		return v
	}
	return "21100-21199"
}

// String is a redacted view of the resolved DSN (password masked) for logging.
func Redact(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	if u.User != nil {
		if _, hasPw := u.User.Password(); hasPw {
			u.User = url.UserPassword(u.User.Username(), "****")
		}
	}
	return fmt.Sprintf("%s", u.String())
}
