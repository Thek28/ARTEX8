package server

import "testing"

func TestIsNotRealNode(t *testing.T) {
	fake := []string{
		"剩余流量：9973.99 GB", "套餐到期：长期有效", "过滤掉14条线路",
		"官网 https://x.com", "距离下次重置还有 5 天", "客服QQ 123",
	}
	for _, n := range fake {
		if !isNotRealNode(n) {
			t.Errorf("应该过滤: %q", n)
		}
	}
	real := []string{"香港01", "日本-优化2", "US-LA-01", "新加坡 IPLC"}
	for _, n := range real {
		if isNotRealNode(n) {
			t.Errorf("不该过滤: %q", n)
		}
	}
}
