package server

// 节点 URI 解析测试。
//
// 覆盖四种主流协议的真实 URI 形态，每个都是机场订阅里实际会出现的写法。
// 加这组测试的直接原因：第一版只解析 vmess，遇到自由猫这类
// SS/Trojan/VLESS 机场会解析出 0 个节点，而错误信息只说"没有解析出可用节点"，
// 看不出是协议不支持。以后新增协议先在这里加用例。

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

func b64(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func TestParseNodeURI_AllProtocols(t *testing.T) {
	cases := []struct {
		name     string
		uri      string
		wantType string
		wantSrv  string
		wantPort int
		wantName string
		wantKeys map[string]any // Raw 里必须有的字段
	}{
		{
			name:     "vmess v2rayN JSON",
			uri:      "vmess://" + b64(`{"v":"2","ps":"香港01","add":"hk.example.com","port":"443","id":"11111111-2222-3333-4444-555555555555","aid":"0","net":"ws","host":"cdn.example.com","path":"/ray","tls":"tls"}`),
			wantType: "vmess",
			wantSrv:  "hk.example.com",
			wantPort: 443,
			wantName: "香港01",
			wantKeys: map[string]any{"uuid": "11111111-2222-3333-4444-555555555555", "network": "ws", "tls": true},
		},
		{
			name:     "vmess Shadowrocket",
			uri:      "vmess://" + b64("auto:bb4501ce-bb63-432e-8594-9a5752c09a6a@p6.example.com:16617") + "?alterId=0&obfs=websocket&path=%2F&obfsParam=cdn.example.com&remark=%E6%97%A5%E6%9C%AC01",
			wantType: "vmess",
			wantSrv:  "p6.example.com",
			wantPort: 16617,
			wantName: "日本01",
			wantKeys: map[string]any{"uuid": "bb4501ce-bb63-432e-8594-9a5752c09a6a", "network": "ws"},
		},
		{
			// 现代主流写法：userinfo 单独 base64
			name:     "ss base64 userinfo",
			uri:      "ss://" + b64("aes-256-gcm:MyP@ssw0rd") + "@sg.example.com:8388#%E6%96%B0%E5%8A%A0%E5%9D%A101",
			wantType: "ss",
			wantSrv:  "sg.example.com",
			wantPort: 8388,
			wantName: "新加坡01",
			wantKeys: map[string]any{"cipher": "aes-256-gcm", "password": "MyP@ssw0rd"},
		},
		{
			// 老写法：整段 base64（含 host:port）
			name:     "ss legacy whole-base64",
			uri:      "ss://" + b64("chacha20-ietf-poly1305:pw123@us.example.com:9443") + "#US-Node",
			wantType: "ss",
			wantSrv:  "us.example.com",
			wantPort: 9443,
			wantName: "US-Node",
			wantKeys: map[string]any{"cipher": "chacha20-ietf-poly1305", "password": "pw123"},
		},
		{
			name:     "ss with obfs plugin",
			uri:      "ss://" + b64("aes-128-gcm:pw@tw.example.com:443") + "?plugin=obfs-local%3Bobfs%3Dhttp%3Bobfs-host%3Dbing.com#TW",
			wantType: "ss",
			wantSrv:  "tw.example.com",
			wantPort: 443,
			wantName: "TW",
			wantKeys: map[string]any{"plugin": "obfs"},
		},
		{
			name:     "trojan plain ws+tls",
			uri:      "trojan://trpass@jp.example.com:443?sni=jp.example.com&type=ws&path=%2Fws&host=cdn.example.com#%E6%97%A5%E6%9C%AC02",
			wantType: "trojan",
			wantSrv:  "jp.example.com",
			wantPort: 443,
			wantName: "日本02",
			wantKeys: map[string]any{"password": "trpass", "network": "ws", "tls": true},
		},
		{
			name:     "vless reality grpc",
			uri:      "vless://aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee@kr.example.com:8443?encryption=none&security=reality&sni=www.microsoft.com&fp=chrome&pbk=PUBKEY123&sid=abcd&type=grpc&serviceName=grpcsvc#%E9%9F%A9%E5%9B%BD01",
			wantType: "vless",
			wantSrv:  "kr.example.com",
			wantPort: 8443,
			wantName: "韩国01",
			wantKeys: map[string]any{"uuid": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "network": "grpc", "tls": true},
		},
		{
			name:     "vless ws+tls",
			uri:      "vless://uuid-1234@hk2.example.com:443?encryption=none&security=tls&sni=hk2.example.com&type=ws&path=%2Fvless#HK2",
			wantType: "vless",
			wantSrv:  "hk2.example.com",
			wantPort: 443,
			wantName: "HK2",
			wantKeys: map[string]any{"uuid": "uuid-1234", "network": "ws", "tls": true},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, ok := parseNodeURI(c.uri)
			if !ok {
				t.Fatalf("解析失败: %s", c.uri[:minInt(60, len(c.uri))])
			}
			if n.Type != c.wantType {
				t.Errorf("type = %q, want %q", n.Type, c.wantType)
			}
			if n.Server != c.wantSrv {
				t.Errorf("server = %q, want %q", n.Server, c.wantSrv)
			}
			if n.Port != c.wantPort {
				t.Errorf("port = %d, want %d", n.Port, c.wantPort)
			}
			if n.Name != c.wantName {
				t.Errorf("name = %q, want %q", n.Name, c.wantName)
			}
			for k, want := range c.wantKeys {
				got, has := n.Raw[k]
				if !has {
					t.Errorf("Raw 缺字段 %q（现有: %v）", k, rawKeys(n.Raw))
					continue
				}
				if got != want {
					t.Errorf("Raw[%q] = %v, want %v", k, got, want)
				}
			}
			// Raw 必须能序列化成 JSON（mihomo 配置要靠它）
			if _, err := json.Marshal(n.Raw); err != nil {
				t.Errorf("Raw 无法序列化: %v", err)
			}
		})
	}
}

func TestParseNodeURI_RejectsBadInput(t *testing.T) {
	bad := []string{
		"http://example.com",
		"ss://",
		"ss://bm90LWJhc2U2NA",                 // 不是合法 base64 userinfo
		"trojan://nohostport",
		"vless://uuidonly",
		"vmess://" + b64(`{"v":"2"}`),         // 缺 add/id
	}
	for _, u := range bad {
		if _, ok := parseNodeURI(u); ok {
			t.Errorf("应该拒绝: %s", u)
		}
	}
}

// ── 小工具 ──

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func joinLines(ls []string) string {
	out := ""
	for i, l := range ls {
		if i > 0 {
			out += "\n"
		}
		out += l
	}
	return out
}

func rawKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
