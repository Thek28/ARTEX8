package server

// mihomo 配置热重载。
//
// 为什么需要：
//   网关型代理池「换 sid」只改了某个节点的 username（一条凭据），
//   节点数量、名称、拓扑全都没变。这种情况下重启整个 mihomo 是浪费：
//     · 要杀进程、等端口释放、再起进程，前后 3~6 秒不可用
//     · 新旧进程容易争抢 17890，实测会报 "mihomo 启动即退出"
//       （新进程 bind 失败退出，旧进程刚好还在退出中）
//
//   正确做法是用 mihomo 自己的配置重载接口：
//     PUT /configs?force=true  {"path": "<config 路径>"}
//   它原地重读配置，端口不断，几百毫秒完成。
//
// 什么时候仍然要重启：
//   端口号、监听地址、进程级参数变化 —— 那些改不了只能重启。
//   本项目里只有「启用/停用代理池」会走重启路径。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Autumn-27/artex/db"
)

// reloadPoolConfig 把最新节点写进 config.yaml，然后让 mihomo 原地重载。
//
// 返回错误时调用方应回退到 startMihomo（完整重启）。
func (s *Server) reloadPoolConfig(p *db.ProxyPool) error {
	poolMgr.mu.Lock()
	workDir := poolMgr.workDir
	running := poolMgr.running
	poolMgr.mu.Unlock()

	if !running || workDir == "" {
		return fmt.Errorf("mihomo 未运行，无法重载")
	}

	cfgPath := filepath.Join(workDir, "config.yaml")
	b, err := json.MarshalIndent(buildMihomoConfig(p), "", "  ")
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		return fmt.Errorf("写配置失败: %w", err)
	}
	// 同 startMihomoOnce：已有文件的权限不会被 WriteFile 改，显式收紧
	_ = os.Chmod(cfgPath, 0o600)

	body, code, err := poolAPI("PUT", "/configs?force=true", map[string]any{"path": cfgPath})
	if err != nil {
		return fmt.Errorf("调用 mihomo 重载失败: %w", err)
	}
	if code != 200 && code != 204 {
		return fmt.Errorf("mihomo 重载返回 HTTP %d: %s", code, truncateStr(string(body), 160))
	}
	return nil
}

func truncateStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
