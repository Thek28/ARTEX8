package server

import (
	"context"
	"testing"
)

// stopTestServerBackground 保证 Server 的后台写手在 t.TempDir() 清理前收工。
//
// New 会拉起任务归档写手、旁路问题快照写手等后台协程，它们可能在测试体结束后
// 仍往数据目录里写（删任务、归档、检查点落盘都会碰到）。POSIX 上 RemoveAll 对
// 「删不掉的非空目录」很宽容，Windows 上会直接失败 —— 表现为偶发的
// "TempDir RemoveAll cleanup: unlinkat ...\tasks: The directory is not empty"，
// 以及测试结束后的 "sql: database is closed" 噪声。
//
// 用法：在测试里 New 之后立刻调用。它注册的 cleanup 是 LIFO 执行的 —— 晚于
// t.TempDir() 注册，因此早于目录清理运行，正好把写手拦在清理之前。
func stopTestServerBackground(t *testing.T, s *Server, cancel context.CancelFunc) {
	t.Helper()
	t.Cleanup(func() {
		cancel()
		s.archiveWG.Wait()
		<-s.side.done
	})
}
