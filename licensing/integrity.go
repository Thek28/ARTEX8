package licensing

import (
	"reflect"
	"syscall"
	"time"
	"unsafe"
)

// IntegrityViolated 报告二进制是否看起来被改过。
//
// 这里不用"整文件哈希" —— Go + garble 下做不到干净的自我哈希（哈希常量本身就在
// 文件里，改它就行，且 -literals 会把标记字符串一起加密，运行时反而找不到）。
//
// 改用**机器码特征检测**，针对的是破解者最省力的那几种改法：
//
//	0xC3        ret              —— 把函数改成"直接返回"，是最常见的 patch
//	0xE9 / 0xEB jmp rel32/rel8   —— 跳到别处，跳过校验
//	0x31 0xC0   xor eax,eax      —— 配合 ret 表示"返回 false"
//	0xB8 xx xx xx xx  mov eax,1  —— 配合 ret 表示"返回 true"
//
// 正常 Go 函数开头是栈帧建立（0x48/0x4C 起头的 mov、sub rsp 之类），
// 不会是这几条。所以命中即视为被改。
//
// 局限要说清楚：这只是"提高门槛"，不是"防得住"。真正做完整性校验需要
// 编译后回填哈希 + 运行时跳过哈希区再重算，那套在 garble -literals 下很难
// 落地（标记字符串会被加密）。这里选了可落地的近似方案。
func IntegrityViolated() bool {
	// 受保护的目标：授权校验链上的关键函数。
	targets := []any{
		DebuggerPresent,
		debuggerPresentPlatform,
		Verify,
		NormalizeIDs,
	}
	for _, fn := range targets {
		if fn == nil {
			continue
		}
		p := reflect.ValueOf(fn).Pointer()
		if p == 0 {
			continue
		}
		if looksLikeTrampoline(p) {
			return true
		}
	}
	return false
}

// looksLikeTrampoline 读函数入口前几个字节，判断是不是被改成了跳板/直接返回。
func looksLikeTrampoline(addr uintptr) bool {
	defer func() { _ = recover() }() // 越界读会 panic，按"可疑"以外的默认处理
	b := unsafe.Slice((*byte)(unsafe.Pointer(addr)), 8)
	if len(b) < 8 {
		return false
	}
	switch b[0] {
	case 0xC3, 0xE9, 0xEB:
		return true
	case 0x31: // xor eax,eax; ret
		if b[1] == 0xC0 || b[1] == 0xD2 {
			return true
		}
	case 0xB8: // mov eax, imm32
		if b[5] == 0xC3 {
			return true
		}
	}
	return false
}

// ---------- 反调试加强 ----------

// 已知的**纯逆向**工具进程名（小写，含 .exe 时也匹配）。
//
// 刻意排除 Wireshark / Charles / mitmproxy / Proxifier / Burp 这类抓包工具：
// 客户本身就是渗透人员，干别的活时这些是常驻的，把它们算作异常等于
// 给正常用户下绊子。只保留"打开就说明在逆你程序"的那几种。
var debuggerProcessNames = []string{
	// 调试器
	"x64dbg", "x32dbg", "ollydbg", "windbg", "cdb", "immunity",
	// 反汇编 / 反编译
	"ida", "ida64", "idaq", "idaq64", "ghidra", "radare2", "rizin", "r2", "cutter",
	"dnspy", "dnspy-x86", "ilspy", "scylla", "scyllahide",
	// 动态插桩
	"frida", "frida-server", "objection",
	// 内存/进程分析（常用于找校验点）
	"cheatengine", "cheatengine-x86_64", "apimonitor", "apispy",
	"processhacker", "systeminformer", "pesieve", "hollows_hunter",
}

// HostileToolPresent 检查本机是否运行着已知的逆向/抓包工具。
//
// 这是"环境判定"而不是"破解判定"：一个正常的渗透人员在干别的活时，
// 电脑上本来就可能开着 Wireshark 或 Burp。所以这个信号**不单独**触发
// 授权失败，只作为加权项交给调用方（见 HostileScore）。
func HostileToolPresent() bool {
	return hostileToolScan() != ""
}

// hostileToolScan 返回命中的第一个工具名，没命中返回空串。
func hostileToolScan() string {
	names := runningProcessNames()
	for _, n := range names {
		for _, bad := range debuggerProcessNames {
			if n == bad || n == bad+".exe" {
				return n
			}
		}
	}
	return ""
}

// runningProcessNames 由各平台文件实现：
// integrity_windows.go 走 Toolhelp 快照，integrity_linux.go 读 /proc，
// integrity_other.go 返回 nil（macOS 取舍见该文件注释）。

// ---------- 延迟触发 ----------
//
// 破解者最想要的是"改完立刻知道成没成"。所以：检测到异常时不立即失败，
// 而是累计 —— 攒够次数或过了时间窗才真正拦。这样他改完跑起来一切正常，
// 二十分钟后任务集体失败，回头已经分不清是哪一版改对了。

var (
	failCount  int32
	firstFail  time.Time
	lastCheck  time.Time
	checkMutex = make(chan struct{}, 1)
)

const (
	// 攒够这么多次异常才拦。定得比正常使用一次会话的调用次数大，
	// 确保正常用户在授权有效时永远不会触顶（只有异常才计数）。
	failThreshold = 8
	// 或者从首次异常算起超过这个时长也拦。
	failWindow = 20 * time.Minute
)

// NoteAnomaly 记录一次异常（调试环境、代码被改、可疑工具）。
func NoteAnomaly() {
	now := time.Now()
	if failCount == 0 {
		firstFail = now
	}
	if failCount < 1<<20 {
		failCount++
	}
	lastCheck = now
}

// AnomalyTripped 报告是否已越过延迟触发阈值。
func AnomalyTripped() bool {
	if failCount >= failThreshold {
		return true
	}
	if failCount > 0 && !firstFail.IsZero() && time.Since(firstFail) > failWindow {
		return true
	}
	return false
}

// ResetAnomaly 在成功激活后清零 —— 正常用户可以随时把计数器洗掉。
func ResetAnomaly() {
	failCount = 0
	firstFail = time.Time{}
	lastCheck = time.Time{}
}

// pin 防止上面的变量被编译器判为未使用而消掉。
var _ = syscall.Getpid
