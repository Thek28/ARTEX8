package server

// MCP 预设模板：把「内置、随包可用」的 MCP server 一键填进表单。
//
// 为什么不直接给一段文档让人手填：
//   command 要写成绝对路径（<ARTEX>/data/tools/python313/python.exe），
//   用户不知道自己的安装目录在哪，手填极容易写错；args 还是 JSON 数组，
//   多一层格式门槛。预设由后端算好真实路径，前端拿到直接填表，只剩
//   「把 FOFA_EMAIL / FOFA_KEY 换成自己的」这一步。
//
// 为什么内置而不是让用户 npx/pip 装：
//   ARTEX 是离线便携包，目标机器上未必有 Node，也不该为了一个 MCP 去联网
//   装依赖。这些脚本只用标准库，跟包走就能跑。

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// mcpPreset 是前端可直接套用的模板。
type mcpPreset struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Transport   string            `json:"transport"`
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	// Note 是给用户看的补充说明（比如去哪拿 key）
	Note string `json:"note"`
}

// pythonForMCP 选出跑内置 MCP 脚本的解释器。
//
// 优先用包内自带的（Windows 一定有 python313；Linux/mac 的包里可能没有），
// 没有再退回系统 python3 —— MCP 脚本只用标准库，系统 python 一样能跑。
func (s *Server) pythonForMCP() (string, bool) {
	cands := []string{
		filepath.Join(s.dataDir, "tools", "python313", "python.exe"),
		filepath.Join(s.dataDir, "tools", "python313", "bin", "python3"),
		filepath.Join(s.dataDir, "tools", "python313", "python3"),
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, true
		}
	}
	// 退回系统解释器
	name := "python3"
	if runtime.GOOS == "windows" {
		name = "python"
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, true
	}
	return "", false
}

// mcpPresetsHandler 返回所有可用预设。
func (s *Server) mcpPresetsHandler(w http.ResponseWriter, r *http.Request) {
	py, hasPy := s.pythonForMCP()
	mcpDir := filepath.Join(s.dataDir, "tools", "mcp")

	out := []mcpPreset{}

	// ── FOFA ──
	fofaScript := filepath.Join(mcpDir, "fofa_mcp.py")
	if hasPy && fileExists(fofaScript) {
		out = append(out, mcpPreset{
			ID:          "fofa",
			Name:        "fofa",
			Description: "FOFA 资产测绘：按语法查互联网资产（app/domain/cert/ip/title/body）",
			Transport:   "stdio",
			Command:     py,
			Args:        []string{fofaScript},
			Env: map[string]string{
				"FOFA_EMAIL": "",
				"FOFA_KEY":   "",
			},
			Note: "FOFA_EMAIL 填账号邮箱，FOFA_KEY 在 fofa.info 个人中心获取。填完保存即可，" +
				"agent 会多出 fofa_search / fofa_account 两个工具。",
		})
	}

	writeJSON(w, 200, map[string]any{
		"presets":      out,
		"python":       py,
		"python_found": hasPy,
		"mcp_dir":      mcpDir,
	})
}
