package server

// 给 agent 的代理池控制工具。
//
// 为什么需要：自动换 IP 是全局开关，但"该不该换"依赖任务性质 ——
//   · 扫目录/跑 POC：目标封了就换         → 应该开
//   · 打登录后台/维持会话：换 IP 会掉登录态 → 应该关
//   · 目标有 IP 白名单：换了直接进不去      → 应该固定当前节点
//
// 这些判断 agent 在执行任务时最清楚（它知道自己在打什么、有没有登录态、
// 目标是不是认 IP），比在界面上让用户手动切更准。所以把控制权交给它，
// 同时用 Description 写清使用时机 —— 只给能力不给指导，它会乱切。
//
// 安全边界：
//   · 只能操作本机代理池的开关与节点，不涉及凭据/配置读写
//   · 关闭自动切换不等于关闭代理池（流量照走，只是不再自动换）
//   · 所有动作立即落库，用户刷新页面就能看到 agent 做了什么

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Autumn-27/artex/db"
	actool "github.com/Autumn-27/norma/tool"
)

func (s *Server) proxyPoolTools() []actool.CoreTool {
	return []actool.CoreTool{s.proxyPoolControlTool()}
}

func (s *Server) proxyPoolControlTool() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: "proxy_pool_control",
		Description: "【IP 代理池控制】查看/切换出口 IP 的自动轮换策略。先 action=status 看当前状态，再决定要不要动。" +
			"什么时候该 auto_off：目标需要保持登录态（换 IP 掉 session）、目标有 IP 白名单、" +
			"或者你已经观察到连续换 IP 反而让目标风控更严。" +
			"什么时候该 auto_on：常规扫描/爆破/爬取，被封了换一条 IP 继续，这是默认值。" +
			"什么时候该 rotate：当前 IP 明确被封（403/验证码/访问被拒）但还想继续用自动切换，" +
			"手动换一条而不是等阈值触发。" +
			"pin 用于固定某个节点（换 IP 会中断登录的任务），unpin 解除固定回到自动选择。" +
			"注意：auto_off 只关自动轮换，不是关代理池 —— 流量仍然走代理，只是源 IP 不再变化。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{
					"type": "string",
					"enum": []any{"status", "auto_on", "auto_off", "rotate", "pin", "unpin"},
					"description": "status=查看当前状态; auto_on=启用封禁自动换IP; " +
						"auto_off=关闭自动换IP(需保持登录态/固定出口时); " +
						"rotate=立刻换一条出口IP; pin=固定到指定节点; unpin=取消固定",
				},
				"node": strParam("action=pin 时填节点名（先 action=status 拿到节点列表）。其它动作为空。"),
			},
			"required": []any{"action"},
		},
		ReadOnly: func(in json.RawMessage) bool {
			var a struct {
				Action string `json:"action"`
			}
			_ = json.Unmarshal(in, &a)
			return a.Action == "status"
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var a struct {
				Action string `json:"action"`
				Node   string `json:"node"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Result{}, fmt.Errorf("参数解析失败: %w", err)
			}
			return s.doProxyPoolAction(strings.ToLower(strings.TrimSpace(a.Action)), strings.TrimSpace(a.Node))
		},
	})
}

// doProxyPoolAction 是工具的实际执行体，也方便单测直接调。
func (s *Server) doProxyPoolAction(action, node string) (actool.Result, error) {
	pg := s.m.pg
	if pg == nil {
		return actool.Result{}, fmt.Errorf("数据库未就绪")
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		return actool.Result{}, err
	}
	if p == nil {
		return actool.Result{}, fmt.Errorf("代理池尚未配置")
	}

	switch action {
	case "status":
		return actool.Text(proxyPoolStatusText(p)), nil

	case "auto_on", "auto_off":
		on := action == "auto_on"
		p.AutoSwitch = on
		if err := pg.SaveProxyPool(p); err != nil {
			return actool.Result{}, err
		}
		s.refreshBanHandler()
		if on {
			resetBanRotate() // 重新开启视为新一轮观察
			return actool.Text("已开启封禁自动换 IP。命中 403/验证码/连接被墙时会自动切到下一个节点。"), nil
		}
		return actool.Text("已关闭自动换 IP。现在出口固定为当前节点，" +
			"遇到封禁也不会自动切换 —— 适合需要保持登录态或目标认 IP 的场景。"), nil

	case "rotate":
		if !p.Enabled || !poolMgr.running {
			return actool.Result{}, fmt.Errorf("代理池未启用，无法切换节点")
		}
		if p.ActiveName != "" {
			return actool.Result{}, fmt.Errorf("当前节点被手动固定（%s），请先 unpin 再切换", p.ActiveName)
		}
		switched, err := s.poolRotate(p)
		if err != nil {
			return actool.Result{}, err
		}
		_ = pg.SaveProxyPool(p)
		invalidatePoolExit()
		return actool.Text(fmt.Sprintf("已切换到节点 %s，出口 IP 已变化。", switched)), nil

	case "pin":
		if node == "" {
			return actool.Result{}, fmt.Errorf("pin 需要指定 node（先用 action=status 查看节点名）")
		}
		found := false
		for _, n := range p.Nodes {
			if n.Name == node {
				found = true
				break
			}
		}
		if !found {
			return actool.Result{}, fmt.Errorf("节点 %q 不在池里，可用节点：%s", node, proxyPoolNodeNames(p))
		}
		if err := poolSwitchTo(node); err != nil {
			return actool.Result{}, err
		}
		p.ActiveName = node
		p.AutoSwitch = false // 固定节点后就别自动换走了，否则"固定"名不副实
		if err := pg.SaveProxyPool(p); err != nil {
			return actool.Result{}, err
		}
		s.refreshBanHandler()
		invalidatePoolExit()
		return actool.Text(fmt.Sprintf("已固定到节点 %s，并关闭自动切换（固定期间换 IP 会中断会话）。", node)), nil

	case "unpin":
		if p.ActiveName == "" {
			return actool.Text("当前没有固定节点，本来就在自动选择。"), nil
		}
		prev := p.ActiveName
		p.ActiveName = ""
		p.AutoSwitch = true // 解除固定后回到自动轮换
		if err := pg.SaveProxyPool(p); err != nil {
			return actool.Result{}, err
		}
		resetBanRotate()
		s.refreshBanHandler()
		return actool.Text(fmt.Sprintf("已取消固定（%s），恢复自动选择与封禁自动换 IP。", prev)), nil
	}
	return actool.Result{}, fmt.Errorf("未知 action: %q", action)
}

// proxyPoolStatusText 生成给人（agent）看的状态摘要。
func proxyPoolStatusText(p *db.ProxyPool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "代理池：%s，%d 个节点\n", map[bool]string{true: "已启用", false: "未启用"}[p.Enabled], len(p.Nodes))
	fmt.Fprintf(&b, "自动换 IP：%s\n", map[bool]string{true: "开", false: "关"}[p.AutoSwitch])
	if p.ActiveName != "" {
		fmt.Fprintf(&b, "当前固定节点：%s（换 IP 会中断会话）\n", p.ActiveName)
	} else {
		b.WriteString("节点选择：自动（按延迟选最快的）\n")
	}
	if cur := poolCurrentNode(); cur != "" {
		fmt.Fprintf(&b, "当前出口节点：%s\n", cur)
	}
	// 出口 IP 用异步版本，别让一次 status 调用卡在探测上
	if ip, _, _ := poolExitIPAsync(false); ip != "" {
		fmt.Fprintf(&b, "当前出口 IP：%s\n", ip)
	}
	if len(p.Nodes) > 0 {
		names := make([]string, 0, len(p.Nodes))
		for _, n := range p.Nodes {
			names = append(names, n.Name)
		}
		fmt.Fprintf(&b, "可用节点：%s\n", strings.Join(names, ", "))
	}
	if p.LastError != "" {
		fmt.Fprintf(&b, "最近错误：%s\n", p.LastError)
	}
	return b.String()
}

func proxyPoolNodeNames(p *db.ProxyPool) string {
	names := make([]string, 0, len(p.Nodes))
	for _, n := range p.Nodes {
		names = append(names, n.Name)
	}
	return strings.Join(names, ", ")
}
