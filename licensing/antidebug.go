package licensing

// DebuggerPresent 报告当前进程是否处于调试环境。
//
// 故意不做结果缓存：底层是 1~2 次 syscall，开销在微秒级；而缓存会留下
// "挂上调试器之后若干秒内仍判为正常"的窗口，正好够破解者截一次校验通过。
//
// 调用方应当把"调试环境"直接当作校验失败处理，而不是打印警告后继续 ——
// 警告等于告诉对方"这里有个校验，你关掉调试器再来"。
func DebuggerPresent() bool {
	return debuggerPresentPlatform()
}
