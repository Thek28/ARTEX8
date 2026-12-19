package server

// go-mitmproxy 的日志从 ARTEX 主日志里分离出去。
//
// 起因：一次真实站点测试里，目录爆破会打出成百上千条
//
//   time="..." level=error msg="Get \"https://target/.aws/\": context canceled"
//
// 这些 level=error 其实是代理的正常记录 —— 目录爆破本来就会有大量 404/超时/
// context canceled。但它们和 ARTEX 自己的 log.Printf 混在同一个 stderr，
// 把 [worker] / [armor] 的关键日志刷出屏幕，排查时直接误判成"worker 卡住"。
//
// 处理：只把 logrus 的输出重定向到单独的 traffic.log，主日志不再被淹没。
// 代理真出问题时照样能在 traffic.log 里查到。

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
)

// initTrafficLog 把 logrus 输出接到 <dataDir>/traffic.log。
// dataDir 为空时退回当前目录。失败则保持默认输出（不影响功能）。
func initTrafficLog(dataDir string) {
	// 测试环境直接丢弃：logrus 会持有文件句柄直到进程退出，
	// 而 t.TempDir() 在用例结束时就要删目录 —— 句柄没释放会报
	// "The process cannot access the file because it is being used by another process"。
	// 生产环境才落盘。
	if testing.Testing() {
		logrus.SetOutput(io.Discard)
		logrus.SetLevel(logrus.ErrorLevel)
		return
	}
	dir := dataDir
	if dir == "" {
		dir = "."
	}
	f, err := os.OpenFile(filepath.Join(dir, "traffic.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Printf("[traffic] 无法打开 traffic.log（代理日志仍混在主日志里）: %v", err)
		return
	}
	logrus.SetOutput(f)
	// 保留 error 及以上，但只写进这个文件。info/debug 是逐请求刷屏的，砍掉。
	logrus.SetLevel(logrus.ErrorLevel)
	log.Printf("[traffic] MITM 代理日志已单独写入 %s", filepath.Join(dir, "traffic.log"))
}
