package db

import (
	"strconv"
	"testing"
)

// VPS 登记表的 CRUD / 定位 / 回连优先选择。
// 需要真库（无 DSN 时整套 PG 测试按包约定 skip）。
func TestVPSHostCRUD(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	// 清干净本次可能残留的行
	defer d.Exec(`DELETE FROM vps_hosts WHERE label LIKE 'test-vps-%'`)

	v, err := d.CreateVPS(&VPSHost{Label: "test-vps-a", Host: "10.0.0.1", Port: 2222,
		User: "ubuntu", SSHKey: "KEYA", Note: "出口", PreferCallback: false, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if v.ID == 0 || v.Label != "test-vps-a" || v.Port != 2222 {
		t.Fatalf("创建结果异常: %+v", v)
	}
	if v.LastCheckAt.IsZero() {
		t.Fatal("last_check_at 应有零值时间戳（schema 默认 1970）")
	}

	// 更新：ssh_key 传空串 = 保留原私钥（掩码回传时靠这条不把密钥清掉）
	v.Label = "test-vps-a2"
	v.SSHKey = ""
	v.PreferCallback = true
	upd, err := d.UpdateVPS(v)
	if err != nil {
		t.Fatal(err)
	}
	if upd.Label != "test-vps-a2" || !upd.PreferCallback {
		t.Fatalf("更新未生效: %+v", upd)
	}
	if upd.SSHKey != "KEYA" {
		t.Fatalf("空 ssh_key 应保留原私钥，得到 %q", upd.SSHKey)
	}

	// 显式新私钥：覆盖
	upd.SSHKey = "KEYB"
	upd2, err := d.UpdateVPS(upd)
	if err != nil {
		t.Fatal(err)
	}
	if upd2.SSHKey != "KEYB" {
		t.Fatalf("显式私钥应覆盖，得到 %q", upd2.SSHKey)
	}

	// 探活台账
	if err := d.SetVPSCheck(v.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetVPS(v.ID)
	if err != nil || got == nil {
		t.Fatalf("GetVPS: %v %v", got, err)
	}
	if !got.LastCheckOK || got.LastCheckMsg != "ok" {
		t.Fatalf("探活结果未落库: %+v", got)
	}

	// 定位：id / 名称 / host
	if byID, _ := d.FindVPS(strconv.FormatInt(v.ID, 10)); byID == nil || byID.ID != v.ID {
		t.Fatal("FindVPS 按 id 应命中")
	}
	if byName, _ := d.FindVPS("test-vps-a2"); byName == nil || byName.ID != v.ID {
		t.Fatal("FindVPS 按名称应命中")
	}
	if byHost, _ := d.FindVPS("10.0.0.1"); byHost == nil || byHost.ID != v.ID {
		t.Fatal("FindVPS 按 host 应命中")
	}
	if miss, _ := d.FindVPS("no-such-vps"); miss != nil {
		t.Fatal("找不到时应返回 nil")
	}

	// 回连优先：唯一一台启用 → PreferredVPSHost 应命中它
	pv, ok := d.PreferredVPSHost()
	if !ok || pv == nil || pv.ID != v.ID {
		t.Fatalf("PreferredVPSHost 应命中唯一启用的一台: %+v ok=%v", pv, ok)
	}

	// 停用后：不再被优先选中（除非没有别的启用项）
	upd2.Enabled = false
	if _, err := d.UpdateVPS(upd2); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.PreferredVPSHost(); ok {
		t.Fatal("没有启用的 VPS 时不应返回优先项")
	}

	// 删除
	if err := d.DeleteVPS(v.ID); err != nil {
		t.Fatal(err)
	}
	if after, _ := d.GetVPS(v.ID); after != nil {
		t.Fatal("删除后应查不到")
	}
}
