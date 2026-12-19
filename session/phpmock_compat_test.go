package session

// phpmock_compat_test.go —— 测试脚手架（自动重建，勿手改）。
//
// 背景：提交 8b03b8b 删掉了重构前的 session/http_shell_test.go（918 行），
// 但 phpMock / probeURL 这些「模拟 PHP 马」的基建仍被 bypass_test.go 与
// http_shell_enc_test.go 引用，导致 session 包测试编译失败
// （undefined: phpMock）。
//
// 本文件只从 git 历史恢复被引用的脚手架，不恢复任何 Test 函数；
// fakeFS 及其 shell 解释器来自 fakeshell_test.go，此处不重复定义。
// 来源：git show 8b03b8b^:session/http_shell_test.go

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

type phpMock struct {
	family  string // eval | assert
	fs      *fakeFS
	pollute string // 响应前后加的回显污染（HTML 噪声）

	mu          sync.Mutex
	disabled    map[string]bool // disable_functions
	mailOn      bool            // mail() 可用（LD_PRELOAD 绕过前提指纹）
	putenvOn    bool            // putenv() 可用
	bypassWorks bool            // 模拟 LD_PRELOAD 构造器真的执行（创建探活标记文件）
	wafExec     bool            // 对执行 payload 返回无哨兵响应（模拟 WAF 吞掉）
	execFns     []string        // 历次执行 payload 选中的函数（断言降级用）
	writeCalls  int             // file_put_contents 调用次数（断言分块用）
	lastOuter   string          // 最近一次执行的外层命令（断言引号规避用）
	execBlocked bool            // 模拟目标禁止 shell 执行（safe_mode_exec_dir）
}

func newPHPMock(family string) *phpMock {
	return &phpMock{family: family, fs: newFakeFS(), disabled: map[string]bool{}}
}

func (m *phpMock) disable(fn string) {
	m.mu.Lock()
	m.disabled[fn] = true
	m.mu.Unlock()
}

func (m *phpMock) isDisabled(fn string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.disabled[fn]
}

var (
	echoConcatRe = regexp.MustCompile(`^echo "([0-9a-f]{8})"\.\(20\+22\)\."([0-9a-f]{12})";$`)
	markerRe     = regexp.MustCompile(`echo "(?:\\n)?([0-9a-f]{8,})";`)
	writeRe      = regexp.MustCompile(`file_put_contents\(base64_decode\("([A-Za-z0-9+/=]*)"\),base64_decode\("([A-Za-z0-9+/=]*)"\),(\w+)\)`)
	readPathRe   = regexp.MustCompile(`\$f=base64_decode\("([A-Za-z0-9+/=]*)"\)`)
	fseekRe      = regexp.MustCompile(`@fseek\(\$h,(\d+)\)`)
	freadRe      = regexp.MustCompile(`fread\(\$h,(\d+)`)
	execCmdRe    = regexp.MustCompile(`\$c=base64_decode\("([A-Za-z0-9+/=]*)"\)`)
	execFnRe     = regexp.MustCompile(`function_exists\("(\w+)"\)`)
	bypassMarkRe = regexp.MustCompile(`\$mk=base64_decode\("([A-Za-z0-9+/=]*)"\)`)
	unlinkRe     = regexp.MustCompile(`@unlink\(base64_decode\("([A-Za-z0-9+/=]*)"\)\)`)
)

// markers 从 payload 提取哨兵对（首个 echo "S" / 末个 echo "\nE")。

func markers(p string) sentinel {
	all := markerRe.FindAllStringSubmatch(p, -1)
	var m sentinel
	if len(all) > 0 {
		m.start = all[0][1]
		m.end = all[len(all)-1][1]
	}
	return m
}

func (m *phpMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p := r.Form.Get("cmd")
	out := m.eval(p)
	_, _ = w.Write([]byte(m.pollute + out + m.pollute))
}

func (m *phpMock) eval(p string) string {
	// 1) 存活探针：echo "S".(20+22)."E";(PHP 字符串拼接 + 算术求值）
	if g := echoConcatRe.FindStringSubmatch(p); g != nil {
		return g[1] + "42" + g[2]
	}
	// 2) family 分辨探针
	if strings.Contains(p, "debug_backtrace") {
		mk := markers(p)
		return mk.start + m.family + mk.end
	}
	// 3) 能力指纹枚举探针（exec 系 + mail/putenv)
	if strings.Contains(p, `foreach(array("exec"`) {
		mk := markers(p)
		var enabled []string
		for _, fn := range phpExecFuncs {
			if !m.isDisabled(fn) {
				enabled = append(enabled, fn)
			}
		}
		m.mu.Lock()
		if m.mailOn {
			enabled = append(enabled, "mail")
		}
		if m.putenvOn {
			enabled = append(enabled, "putenv")
		}
		m.mu.Unlock()
		extra := ""
		if !m.execBlocked {
			extra = "EXECRUN,"
		}
		return mk.start + strings.Join(enabled, ",") + "," + extra + mk.end
	}
	// 3b) LD_PRELOAD 绕过触发探针：putenv + mail() → 模拟动态链接器执行构造器
	// (bypassWorks 时往探活标记路径写文件，模拟 .so 构造器的 open/write/_exit)。
	if strings.Contains(p, "LD_PRELOAD") {
		mk := markers(p)
		m.mu.Lock()
		mail, putenv, works := m.mailOn, m.putenvOn, m.bypassWorks
		m.mu.Unlock()
		if !mail || !putenv {
			return mk.start + "NOBYPASS\n" + mk.end
		}
		if works {
			if g := bypassMarkRe.FindStringSubmatch(p); g != nil {
				mark, _ := base64.StdEncoding.DecodeString(g[1])
				m.fs.writeFile(string(mark), []byte("K"), false) // 构造器探活标记
			}
			return mk.start + "BYPASSOK\n" + mk.end
		}
		return mk.start + "BYPASSFAIL\n" + mk.end
	}
	// 3c) 静默清理探针：@unlink(base64_decode(...))
	if g := unlinkRe.FindStringSubmatch(p); g != nil && !writeRe.MatchString(p) {
		mk := markers(p)
		path, _ := base64.StdEncoding.DecodeString(g[1])
		m.fs.remove(string(path))
		return mk.start + "\n" + mk.end
	}
	// 4) 写文件
	if g := writeRe.FindStringSubmatch(p); g != nil {
		mk := markers(p)
		path, _ := base64.StdEncoding.DecodeString(g[1])
		data, _ := base64.StdEncoding.DecodeString(g[2])
		m.mu.Lock()
		m.writeCalls++
		m.mu.Unlock()
		if strings.HasPrefix(string(path), "/nowrite/") {
			return mk.start + "WRITEFAIL\n" + mk.end
		}
		m.fs.writeFile(string(path), data, g[3] == "FILE_APPEND")
		return mk.start + "WRITEOK\n" + mk.end
	}
	// 5) 读文件
	if strings.Contains(p, "fopen") {
		mk := markers(p)
		g := readPathRe.FindStringSubmatch(p)
		path, _ := base64.StdEncoding.DecodeString(g[1])
		data, ok := m.fs.readFile(string(path))
		if !ok {
			return mk.start + "READFAIL\n" + mk.end
		}
		var off, size int
		fmt.Sscanf(fseekRe.FindStringSubmatch(p)[1], "%d", &off)
		fmt.Sscanf(freadRe.FindStringSubmatch(p)[1], "%d", &size)
		if off > len(data) {
			off = len(data)
		}
		end := off + size
		if end > len(data) {
			end = len(data)
		}
		return mk.start + base64.StdEncoding.EncodeToString(data[off:end]) + "\n" + mk.end
	}
	// 6) 命令执行
	if g := execCmdRe.FindStringSubmatch(p); g != nil {
		fn := execFnRe.FindStringSubmatch(p)[1]
		cmd, _ := base64.StdEncoding.DecodeString(g[1])
		m.mu.Lock()
		m.execFns = append(m.execFns, fn)
		m.lastOuter = string(cmd)
		waf := m.wafExec
		m.mu.Unlock()
		if waf {
			return "<html>blocked</html>" // 无哨兵:WAF 吞掉
		}
		mk := markers(p)
		if m.isDisabled(fn) {
			return mk.start + "NOFUNC\n" + mk.end // function_exists 为假 → else 分支
		}
		out, _ := m.fs.run(string(cmd))
		return mk.start + out + "\n" + mk.end
	}
	// 7) 未知 payload:PHP parse error → 空回显（马不回哨兵）
	return ""
}

// ---------------- 模拟 JSP / ASPX 命令回显马 ----------------

func probeURL(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}
