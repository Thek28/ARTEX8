package db

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

// 端到端：写一条带结构化复现的 finding，读回来确认 JSONB 完整。
// 需要 ARTEX_PG_DSN（CI 里设，本地跑会 skip）。
func TestRecordFindingWithReproduction(t *testing.T) {
	dsn := os.Getenv("ARTEX_PG_DSN")
	if dsn == "" {
		t.Skip("跳过：没有 ARTEX_PG_DSN")
	}
	db, err := Open(dsn)
	if err != nil {
		t.Fatalf("连库失败: %v", err)
	}
	defer db.Close()

	var expID int64
	if err := db.QueryRow(`INSERT INTO explorations(description, goal) VALUES ('repro-test','repro-test') RETURNING id`).Scan(&expID); err != nil {
		t.Fatalf("建 exploration 失败: %v", err)
	}
	defer db.Exec(`DELETE FROM explorations WHERE id=$1`, expID)

	store := db.Exploration(expID)
	repro := json.RawMessage(`{"entry_point":"https://t/login","steps":[{"request":"POST /login","proves":"可登录"}]}`)
	norm, err := NormalizeReproduction(repro)
	if err != nil {
		t.Fatalf("清洗失败: %v", err)
	}

	out, err := store.RecordFinding(context.Background(), RecordFindingInput{
		VulnClass: "SQL 注入", Name: "登录注入", Severity: "critical",
		Summary: "盲注", Evidence: "payload", Worker: "worker",
		Reproduction: norm,
	})
	if err != nil {
		t.Fatalf("落库失败: %v", err)
	}

	f, err := db.GetFinding(out.FindingID)
	if err != nil || f == nil {
		t.Fatalf("读回失败: %v", err)
	}
	if len(f.Reproduction) == 0 {
		t.Fatal("reproduction 没落库")
	}
	var rep Reproduction
	if err := json.Unmarshal(f.Reproduction, &rep); err != nil {
		t.Fatalf("读回的 reproduction 不是合法 JSON: %v", err)
	}
	if rep.EntryPoint != "https://t/login" || len(rep.Steps) != 1 {
		t.Errorf("读回内容不对: %+v", rep)
	}
	t.Logf("✓ 落库并读回: entry=%s steps=%d", rep.EntryPoint, len(rep.Steps))

	db.Exec(`DELETE FROM findings WHERE id=$1`, out.FindingID)
}
