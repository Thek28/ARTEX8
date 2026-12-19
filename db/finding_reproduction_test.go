package db

import (
	"encoding/json"
	"testing"
)

// 结构化复现的清洗规则。
func TestNormalizeReproduction(t *testing.T) {
	// 空 / null → nil
	for _, raw := range []string{"", "null", "{}"} {
		got, err := NormalizeReproduction(json.RawMessage(raw))
		if err != nil {
			t.Errorf("%q 不该报错: %v", raw, err)
		}
		if got != nil {
			t.Errorf("%q 应返回 nil，实际 %s", raw, got)
		}
	}

	// 合法：两步
	valid := `{"entry_point":"https://x.com/login","prerequisites":["需要普通账号","  ","需关闭 2FA"],
		"steps":[{"request":"POST /login","response":"200 OK","proves":"能登录"},{"request":"GET /admin","traffic_ids":["t1","t2",""]}],
		"provenance":"10-28 于测试机"}`
	got, err := NormalizeReproduction(json.RawMessage(valid))
	if err != nil {
		t.Fatalf("合法输入报错: %v", err)
	}
	var rep Reproduction
	if err := json.Unmarshal(got, &rep); err != nil {
		t.Fatalf("输出不是合法 JSON: %v", err)
	}
	if rep.EntryPoint != "https://x.com/login" {
		t.Errorf("entry_point 丢了: %q", rep.EntryPoint)
	}
	if len(rep.Prerequisites) != 2 {
		t.Errorf("空前置条件应被去掉，剩 2 条，实际 %d: %v", len(rep.Prerequisites), rep.Prerequisites)
	}
	if len(rep.Steps) != 2 {
		t.Fatalf("步骤数应为 2，实际 %d", len(rep.Steps))
	}
	if len(rep.Steps[1].TrafficIDs) != 2 {
		t.Errorf("空 traffic_id 应被去掉，剩 2 个，实际 %d", len(rep.Steps[1].TrafficIDs))
	}

	// 缺 request → 报错
	bad := `{"steps":[{"request":"  "}]}`
	if _, err := NormalizeReproduction(json.RawMessage(bad)); err == nil {
		t.Error("缺 request 的步骤应该报错")
	}

	// 步骤过多 → 报错
	tooMany := `{"steps":[` 
	for i := 0; i < MaxReproSteps+1; i++ {
		if i > 0 {
			tooMany += ","
		}
		tooMany += `{"request":"GET /x"}`
	}
	tooMany += `]}`
	if _, err := NormalizeReproduction(json.RawMessage(tooMany)); err == nil {
		t.Errorf("超过 %d 步应报错", MaxReproSteps)
	}
}
