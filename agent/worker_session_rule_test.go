package agent

import (
	"strings"
	"testing"
)

// worker 可以用 Bash 自写脚本投放马，但必须通过 register_session 登记；否则
// WebShell 管理页/后续规划都看不到它（task 588 的实际教训）。这条纪律是
// 代码固定的，DB 正文覆盖也删不掉。
func TestWorkerSystemRequiresSessionRegistration(t *testing.T) {
	in := workerSystem("127.0.0.1:8788", "", "D:/ARTEX/data", "D:/ARTEX/data/run", false, 0)
	for _, want := range []string{
		"会话登记铁律",
		"register_session",
		"phpxor",
		"16 字节 XOR 密钥",
		"未登记 = 该意图未完成",
	} {
		if !strings.Contains(in, want) {
			t.Errorf("worker system prompt missing %q", want)
		}
	}
}
