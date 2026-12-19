package db

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

// 端到端：带 step_index 的流量绑定真的写进 finding_traffic_bindings 并能读回。
//
// 需要 ARTEX_PG_DSN（指向 *_test 库），否则跳过。
func TestTrafficBindingStepIndexE2E(t *testing.T) {
	dsn := os.Getenv("ARTEX_PG_DSN")
	if dsn == "" {
		t.Skip("跳过：没有 ARTEX_PG_DSN")
	}
	db, err := Open(dsn)
	if err != nil {
		t.Fatalf("连库失败: %v", err)
	}
	defer db.Close()

	// 建 exploration + finding
	var expID int64
	if err := db.QueryRow(`INSERT INTO explorations(description, goal) VALUES ('step-e2e','step-e2e') RETURNING id`).Scan(&expID); err != nil {
		t.Fatalf("建 exploration: %v", err)
	}
	defer db.Exec(`DELETE FROM explorations WHERE id=$1`, expID)

	now := time.Now().Unix()
	// ID 必须与内容哈希一致：先构造内容，再用 TrafficSnapshotID 算 ID。
	snap := TrafficEvidenceSnapshot{
		SourceTrafficID: "tr-e2e-1", CapturedAt: now,
		URL: "https://demo.test/login", Method: "POST", Status: 302,
		ContentType: "text/html", ReqHead: "POST /login HTTP/1.1", RespHead: "HTTP/1.1 302 Found",
		ReqHash: "h1", RespHash: "h2", ReqLen: 42, RespLen: 12,
	}
	snap.ID = TrafficSnapshotID(snap)

	// 直接走 RecordFindingTx：它内部会 AddFindingTrafficTx
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback()

	repro, _ := NormalizeReproduction(json.RawMessage(`{"entry_point":"https://demo.test/login","steps":[{"request":"POST /login","traffic_ids":["PLACEHOLDER"]}]}`))
	out, err := RecordFindingTx(t.Context(), tx, RecordFindingInput{
		ExplorationID: expID, VulnClass: "SQL 注入", Name: "带步号", Severity: "critical",
		Summary: "s", Evidence: "e", Worker: "worker", Reproduction: repro,
	}, []PreparedTrafficEvidence{{Ref: TrafficRef{TrafficID: snap.ID, Role: "proof", Note: "证明绕过", StepIndex: 0}, Snapshot: snap}})
	if err != nil {
		t.Fatalf("RecordFindingTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	defer db.Exec(`DELETE FROM findings WHERE id=$1`, out.FindingID)
	defer db.Exec(`DELETE FROM traffic_evidence_snapshots WHERE id=$1`, snap.ID)

	// 读回绑定，确认 step_index 落库
	traffic, err := db.GetFindingTraffic(context.Background(), out.FindingID)
	if err != nil {
		t.Fatalf("读绑定: %v", err)
	}
	if traffic == nil || len(traffic.Bindings) != 1 {
		t.Fatalf("绑定数应为 1，实际 %+v", traffic)
	}
	b := traffic.Bindings[0]
	if b.StepIndex == nil {
		t.Fatal("step_index 没落库（读到 nil）")
	}
	if *b.StepIndex != 0 {
		t.Errorf("step_index 应为 0，实际 %d", *b.StepIndex)
	}
	if b.Snapshot.ReqHead != snap.ReqHead {
		t.Errorf("快照 req_head 不对: %q", b.Snapshot.ReqHead)
	}
	t.Logf("✓ 绑定读回: step_index=%d role=%s req_head=%q", *b.StepIndex, b.Role, b.Snapshot.ReqHead)
}
