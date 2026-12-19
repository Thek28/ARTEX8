package db

import (
	"fmt"
	"database/sql"
	"encoding/json"
	"time"
)

// ProxyPoolNode 是订阅解析出来的一个节点。
//
// 只存"翻译后的 clash 节点结构"（server/port/uuid/...），不存原始订阅文本 ——
// 原始订阅是一整块 base64，每次换节点都要重新解析，存结构更直接，
// 也方便前端展示名字、延迟、当前状态。
type ProxyPoolNode struct {
	Name   string `json:"name"`   // 节点名（来自订阅 remark，或 host:port）
	Server string `json:"server"` // 服务器地址
	Port   int    `json:"port"`   //
	Type   string `json:"type"`   // vmess / vless / trojan / ss
	Delay  int    `json:"delay"`  // 最近一次测速（毫秒，0=未知，-1=失败）
	Alive  bool   `json:"alive"`  // 最近一次检测是否可用
	// Clash 原始配置。生成 mihomo config.yaml 时直接用，避免二次翻译出错。
	Raw map[string]any `json:"raw"`
}

// ProxyPool 是代理池的持久化状态。全局只有一条（id 固定为 1）。
//
// 设计取舍：不做多订阅管理。实测用户场景是"一个机场订阅 30 个节点"，
// 多订阅只会让"当前用哪个"变复杂。要换订阅就重贴 URL。
// 代理池的两种来源。
//
// subscription：机场订阅（vmess/ss/trojan/vless 节点列表），解析出节点交给 mihomo。
// gateway     ：网关型住宅代理（CLIProxy / IPIDEA 这类）。这类服务不给你节点列表，
//
//	给的是一个固定的网关地址 + 账密，靠**用户名里的参数**决定出口：
//
//	  acct123-region-US-sid-abc123-t-15
//	  └─账号────┘ └─地区─┘ └─会话─┘ └时长┘
//
//	改 sid 就是换一个出口 IP。所以平台的处理方式是：用同一个网关 +
//	不同的 sid 生成 N 个 mihomo http 节点，每个节点等于一条独立 IP。
//	切节点 = 换 IP，测速/健康检查/封禁自动切换全部复用现成逻辑。
const (
	PoolKindSubscription = "subscription"
	PoolKindGateway      = "gateway"
	// PoolKindStatic 是「长效静态 ISP」：固定 IP:端口 + 固定账密，一条一条买。
	// 服务商（ClipProxy 静态 IP 等）给的就是 socks5://user:pass@host:port 这种，
	// 直接粘进清单即可。和 gateway 的区别：gateway 是同一个入口靠 sid 换 IP，
	// static 是每条 IP 独立、各自一套账密。
	PoolKindStatic = "static"
)

// GatewayConfig 是网关型代理的配置。
type GatewayConfig struct {
	Host     string `json:"host"`     // 网关域名，如 us2.cliproxy.io
	Port     int    `json:"port"`     // 网关端口，如 3010
	Username string `json:"username"` // 账号部分（不含 sid），如 acct123-region-US
	Password string `json:"password"` //
	// Duration 是粘性会话时长（分钟）。CLIProxy 支持 1-120 分钟；
	// 到时间后即使 sid 不变也会换 IP，所以设长一点能保证一个节点稳定。
	Duration int `json:"duration"`
	// NodeCount 是生成多少个 sid 节点（=多少条可用 IP）。默认 10。
	// 太多会占内存（每个节点一条 mihomo 内部连接池），太少换得不勤。
	NodeCount int `json:"node_count"`
	// Scheme 是 mihomo 节点类型：http 或 socks5。CLIProxy 的 3010 实测是 HTTP。
	Scheme string `json:"scheme"`
	// Upstream 是「前置代理」：连网关之前先经过它出去。
	//
	// 为什么需要：CLIProxy 这类服务会拒绝大陆 IP 直连网关
	// （实测返回 forbidden ip=... not supported），但通过一个能出国的
	// 本地代理再连就没问题。填了它之后，mihomo 的每个 GW 节点都会带
	// dialer-proxy 指向前置节点，形成「本机 → 前置 → 网关 → 目标」。
	//
	// 格式：http://127.0.0.1:7892 或 socks5://127.0.0.1:7892
	Upstream string `json:"upstream"`
	// Account 是纯账号（如 acct123），不含任何参数。
	// 与 Username 的关系：用户可以直接填完整用户名（含 -region-/-sid-），
	// 也可以只填账号 + 用下面的 Region/SessionType 让平台拼。
	Account string `json:"account"`
	// Region 是国家/地区代码（ISO 3166-1）：Rand=全球随机、US、JP、SG、HK…
	// 留空按 Rand 处理。
	Region string `json:"region"`
	// SessionType 决定出口 IP 的稳定性：
	//   sticky   —— 固定会话，N 个 sid 对应 N 条固定 IP，可切换（默认）
	//   rotating —— 每次请求由服务商自动换 IP，只需要 1 个节点
	SessionType string `json:"session_type"`
}

// StaticConfig 是静态代理池的配置。
type StaticConfig struct {
	// Lines 是用户粘贴的原始清单，每行一条。保存原文而不是只存解析结果 ——
	// 用户回头要改的时候能看到自己当初粘的是什么，且解析规则变了可以重解析。
	Lines string `json:"lines"`
	// Scheme 是 host:port|user|pass 这种简写方式的默认协议（URL 写法自带协议，不受它影响）。
	Scheme string `json:"scheme"`
	// Upstream 是前置代理：这些静态 IP 大多拒绝大陆直连，必须先经一个能出国的通道。
	// 生成的每个节点都会挂 dialer-proxy 指向它。
	Upstream string `json:"upstream"`
}

type ProxyPool struct {
	// Kind 区分来源：subscription（默认，向后兼容老配置）或 gateway。
	// 空值按 subscription 处理 —— 存量配置里没这个字段。
	Kind    string         `json:"kind"`
	Gateway *GatewayConfig `json:"gateway,omitempty"`
	Static  *StaticConfig  `json:"static,omitempty"`

	SubscriptionURL string          `json:"subscription_url"` // 订阅地址
	Nodes           []ProxyPoolNode `json:"nodes"`            // 解析出的节点

	// 内置前置代理：ARTEX 自己起一个 mihomo 跑这份机场订阅，把出口当作
	// 「前置代理」给代理池用，用户机器上就不必再装 Clash。
	//
	// 典型场景：住宅代理网关（CLIProxy 这类）拒绝从大陆直连，必须经境外出口；
	// 而客户机器上未必有 Clash。勾上它、填个机场订阅，ARTEX 自己搞定。
	BuiltinUpstream       bool      `json:"builtin_upstream"`
	BuiltinUpstreamURL    string    `json:"builtin_upstream_url"`    // 机场订阅地址（支持 Clash YAML / base64）
	BuiltinUpstreamNodes  []ProxyPoolNode `json:"builtin_upstream_nodes,omitempty"` // 上次解析出的节点（展示用）
	BuiltinUpstreamPort   int       `json:"builtin_upstream_port"`   // 运行端口（0=未运行）
	BuiltinUpstreamErr    string    `json:"builtin_upstream_error"`  // 启动/拉取失败原因
	// BuiltinUpstreamFilter 是内置前置的节点筛选正则（mihomo proxy-group.filter）。
	//
	// 为什么需要：住宅代理网关（arxlabs 这类）对来源 IP 有限制，机场订阅里
	// 46 个节点实测只有 6 个能过网关。url-test 在全部节点里挑最快的，选中
	// 不可用节点的概率高达 87%，表现就是「内置前置时好时坏、成功率 1/5」。
	// 填了这个正则后 url-test 只在匹配的节点里选，成功率才能上来。
	// 空值 = 不筛选（沿用旧行为）。
	BuiltinUpstreamFilter string `json:"builtin_upstream_filter"`
	ActiveName      string          `json:"active_name"`      // 当前选中的节点名（空=url-test 自动）
	Enabled         bool            `json:"enabled"`          // 代理池是否启用（拉起 mihomo）
	AutoSwitch      bool            `json:"auto_switch"`      // 遇到封禁是否自动切换
	FailCount       int             `json:"fail_count"`       // 连续失败计数
	// PrevProxy 是「启用代理池之前」的 global_proxy 值。
	// 停用时恢复它 —— 用户原本可能配着别的出口代理（自建 SS/机场客户端），
	// 启用代理池把 global_proxy 覆盖掉之后，停用不该让他变成直连。
	PrevProxy string `json:"prev_proxy"`
	// Skipped 记录「启动时被 mihomo 拒绝、已自动剔除」的节点说明。
	// 与 LastError 分开：剔除是正常降级（订阅里有个坏节点），不是失败，
	// 不该让用户以为整个代理池坏了。
	Skipped     []string  `json:"skipped"`
	LastFetchAt time.Time `json:"last_fetch_at"` // 上次拉订阅时间
	LastError   string    `json:"last_error"`    // 上次操作的错误（给前端显示）
	UpdatedAt   time.Time `json:"updated_at"`
}

// ProxyPoolPort 是 mihomo 混合代理端口的**默认首选值**（SOCKS5 + HTTP）。
// 选 17890 而不是常用端口：避免和用户已占用的 1080/7890/8080 冲突。
//
// 注意：这只是首选值，不是写死的实际端口。换台机器 17890 可能已被占用，
// 用户也可能想换端口 —— 实际端口在启用时代码里探一个空闲的（见
// server/proxypool.go 的 pickPoolPorts），再经 SetProxyPoolPort 落到下面
// 的运行时变量；ProxyPoolURL() 读的就是那个变量。
const (
	ProxyPoolPort     = 17890
	ProxyPoolAPIPort  = 17891
	ProxyPoolGroupTag = "ARTEX-POOL"
)

// 运行时实际端口。默认等于首选值；启用代理池时按可用性重选。
var (
	proxyPoolPort    = ProxyPoolPort
	proxyPoolAPIPort = ProxyPoolAPIPort
)

// SetProxyPoolPort 记录本次实际使用的端口（mihomo 按它启动之后调用）。
func SetProxyPoolPort(mixed, api int) {
	if mixed > 0 {
		proxyPoolPort = mixed
	}
	if api > 0 {
		proxyPoolAPIPort = api
	}
}

// ProxyPoolPorts 返回当前实际使用的 (mixed, api) 端口。
func ProxyPoolPorts() (int, int) { return proxyPoolPort, proxyPoolAPIPort }

// proxyPoolKey 是 settings 表里存代理池 JSON 的键。
const proxyPoolKey = "proxy_pool"

// normalizePoolFields 做一次轻量自愈：订阅型池不该带内置前置标记
// （内置前置只服务于网关型/静态型服务的前置通道）。历史数据可能残留
// builtin_upstream=true + 陈旧端口，界面会显示"已在 17894 运行"造成误解。
func normalizePoolFields(p *ProxyPool) *ProxyPool {
	if p == nil {
		return p
	}
	if p.Kind == PoolKindSubscription {
		p.BuiltinUpstream = false
		p.BuiltinUpstreamURL = ""
		p.BuiltinUpstreamNodes = nil
		p.BuiltinUpstreamPort = 0
		p.BuiltinUpstreamErr = ""
	}
	return p
}

// GetProxyPool 读代理池配置；不存在返回空结构（不是错误）。
func (d *DB) GetProxyPool() (*ProxyPool, error) {
	var raw string
	err := d.QueryRow(`SELECT value FROM settings WHERE key=$1`, proxyPoolKey).Scan(&raw)
	if err == sql.ErrNoRows {
		return &ProxyPool{}, nil
	}
	if err != nil {
		return nil, err
	}
	var p ProxyPool
	if raw == "" {
		return &p, nil
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		// 解析失败当作空配置，但把错误留给调用方判断（不要静默吞掉）
		return &ProxyPool{}, nil
	}
	return normalizePoolFields(&p), nil
}

// SaveProxyPool 写代理池配置。
func (d *DB) SaveProxyPool(p *ProxyPool) error {
	if p == nil {
		return nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return d.SetSetting(proxyPoolKey, string(b))
}

// ProxyPoolURL 返回 mihomo 混合代理的本地地址，供 global_proxy 使用。
// 端口是运行时的（可能不是 17890），见 SetProxyPoolPort。
func ProxyPoolURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", proxyPoolPort)
}
