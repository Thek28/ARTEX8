package session

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// 连接模型（人工登记的马不一定是菜刀式单字段）：
//   - method=GET 时同样的字段编进查询串；
//   - cmd_param 非空时改成传统双字段马（pass=<口令值> + <cmd_param>=<载荷>）；
//   - 响应体按 encoding 解码（auto 时非 UTF-8 走 GB18030 兜底）。
func TestHTTPShellTransportModelsAndEncoding(t *testing.T) {
	var mu sync.Mutex
	var gotMethod string
	var gotForm url.Values
	var gotRawQuery string
	reply := "ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		gotMethod, gotForm, gotRawQuery = r.Method, r.Form, r.URL.RawQuery
		mu.Unlock()
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()

	// 1) 菜刀式 + POST（历史默认，回归保证没被改坏）
	sh, err := NewHTTPShell(srv.URL, "cmd", "phpcmd")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sh.post(context.Background(), url.Values{"cmd": {"whoami"}}, 0); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if gotMethod != http.MethodPost || gotForm.Get("cmd") != "whoami" {
		t.Fatalf("菜刀式 POST 报文不对: method=%s form=%v", gotMethod, gotForm)
	}
	mu.Unlock()

	// 2) 双字段马 + GET：pass=<口令值> + cmd=<载荷>，全部进查询串
	sh2, err := NewHTTPShell(srv.URL, "myPass", "phpcmd")
	if err != nil {
		t.Fatal(err)
	}
	sh2.SetTransport("GET", "cmd", "auto", "linux")
	if _, err := sh2.post(context.Background(), url.Values{"myPass": {"id"}}, 0); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if gotMethod != http.MethodGet {
		t.Fatalf("method 应为 GET，实际 %s", gotMethod)
	}
	if gotForm.Get("pass") != "myPass" || gotForm.Get("cmd") != "id" {
		t.Fatalf("双字段 GET 查询串不对: %q (raw=%s)", gotForm.Encode(), gotRawQuery)
	}
	mu.Unlock()

	// 3) 双字段马 + POST：同样两字段，走表单
	sh3, _ := NewHTTPShell(srv.URL, "myPass", "phpcmd")
	sh3.SetTransport("POST", "exec", "auto", "")
	if _, err := sh3.post(context.Background(), url.Values{"myPass": {"whoami"}}, 0); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if gotForm.Get("pass") != "myPass" || gotForm.Get("exec") != "whoami" {
		t.Fatalf("双字段 POST 表单不对: %v", gotForm)
	}
	mu.Unlock()

	// 4) 响应编码：GBK 字节在 auto 下被解码成中文
	gbk, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("目录列表"))
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	reply = string(gbk)
	mu.Unlock()
	body, err := sh.post(context.Background(), url.Values{"cmd": {"dir"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if body != "目录列表" {
		t.Fatalf("auto 编码应把 GBK 解成中文，实际 %q", body)
	}
	// 显式 utf-8：不做兜底（保持原始字节语义）
	sh4, _ := NewHTTPShell(srv.URL, "cmd", "phpcmd")
	sh4.SetTransport("POST", "", "utf-8", "")
	body4, err := sh4.post(context.Background(), url.Values{"cmd": {"dir"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if body4 == "目录列表" || !strings.ContainsAny(body4, "\x80") {
		t.Fatalf("显式 utf-8 应保持原始字节，实际 %q", body4)
	}
}

// decodeShellOutput 的纯函数面（含非法编码回退）。
func TestDecodeShellOutput(t *testing.T) {
	utf8Raw := []byte("hello 世界")
	if got := decodeShellOutput(utf8Raw, "auto"); got != "hello 世界" {
		t.Fatalf("auto 对合法 UTF-8 应原样: %q", got)
	}
	gbkRaw, _ := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("中文输出"))
	if got := decodeShellOutput(gbkRaw, "gbk"); got != "中文输出" {
		t.Fatalf("gbk 解码: %q", got)
	}
	if got := decodeShellOutput(gbkRaw, "auto"); got != "中文输出" {
		t.Fatalf("auto 兜底 GB18030: %q", got)
	}
}
