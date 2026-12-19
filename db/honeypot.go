package db

// 批 6 L1 蜜罐静态签名识别(HONEYPOT-DETECTION-DESIGN.md 二·L1):db 层只做
// 存取,签名匹配逻辑全部在 honeydetect 包。评分与证据由 server/agent 挂点在
// service 资产落库后写入;planner 注入与 UI 经这里读出。

import (
	"encoding/json"
	"fmt"
)

// SetAuthenticityScore 写入业务真实性分(0-1)。只升不降:证据越多越可信,
// 单次抓取失败不该把已有证据清零。
func (s *AssetStore) SetAuthenticityScore(assetID int64, score float64) error {
	if assetID <= 0 || score <= 0 {
		return nil
	}
	_, err := s.db.Exec(`UPDATE assets SET authenticity_score = GREATEST(COALESCE(authenticity_score,0), $2) WHERE id = $1`, assetID, score)
	return err
}

// SetHoneypotState 写入资产的蜜罐处置状态('' / suspected / confirmed)。
// 状态只升不降:confirmed 不会被后续 suspected 覆盖(避免一次干净复测把封锁解掉)。
func (s *AssetStore) SetHoneypotState(assetID int64, state string) error {
	if assetID <= 0 || state == "" {
		return nil
	}
	rank := map[string]int{"": 0, "suspected": 1, "confirmed": 2}
	if rank[state] == 0 {
		return nil
	}
	_, err := s.db.Exec(`
UPDATE assets SET honeypot_state = CASE
  WHEN honeypot_state = 'confirmed' THEN 'confirmed'
  WHEN $2 = 'confirmed' THEN 'confirmed'
  ELSE 'suspected' END
WHERE id = $1`, assetID, state)
	return err
}

// HoneypotState 读资产当前处置状态。
func (s *AssetStore) HoneypotState(assetID int64) (string, error) {
	var st string
	err := s.db.QueryRow(`SELECT COALESCE(honeypot_state,'') FROM assets WHERE id = $1`, assetID).Scan(&st)
	return st, err
}

// SetHoneypotScore 写入资产的蜜罐评分与证据。重复评估取更高分,证据(JSON 数组
// 文本)合并去重;评分不升且证据无新增时不动行(幂等)。
func (s *AssetStore) SetHoneypotScore(assetID int64, score float64, evidence []string) error {
	if assetID <= 0 || score <= 0 {
		return nil
	}
	var curScore float64
	var curEvidence string
	if err := s.db.QueryRow(
		`SELECT honeypot_score, COALESCE(honeypot_evidence,'') FROM assets WHERE id = $1`,
		assetID).Scan(&curScore, &curEvidence); err != nil {
		return err
	}
	merged := MergeHoneypotEvidence(curEvidence, evidence)
	if score < curScore {
		score = curScore // 取更高分
	}
	if score == curScore && merged == curEvidence {
		return nil
	}
	_, err := s.db.Exec(
		`UPDATE assets SET honeypot_score = $2, honeypot_evidence = $3 WHERE id = $1`,
		assetID, score, merged)
	return err
}

// MergeHoneypotEvidence 把新命中证据合并进已有证据(JSON 数组文本),去重;
// 旧值不是合法 JSON 数组时按无旧值处理(不丢新证据)。
func MergeHoneypotEvidence(existing string, add []string) string {
	var items []string
	if existing != "" {
		_ = json.Unmarshal([]byte(existing), &items)
	}
	seen := map[string]bool{}
	for _, it := range items {
		seen[it] = true
	}
	for _, it := range add {
		if it == "" || seen[it] {
			continue
		}
		seen[it] = true
		items = append(items, it)
	}
	if len(items) == 0 {
		return ""
	}
	b, err := json.Marshal(items)
	if err != nil {
		return existing
	}
	return string(b)
}

// HoneypotAsset 是 planner 注入用的一行疑似蜜罐资产。
type HoneypotAsset struct {
	ID       int64
	Label    string // url,否则 host:port
	Score    float64
	State    string // '' / suspected / confirmed
	Evidence string // JSON 数组文本
}

// HoneypotAssetsByTask 列出本任务 score>0 的资产,按评分降序,limit<=0 默认 20。
func (s *AssetStore) HoneypotAssetsByTask(taskID int64, limit int) ([]HoneypotAsset, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
SELECT id, COALESCE(url,''), COALESCE(domain,''), COALESCE(ip,''), port,
       honeypot_score, COALESCE(honeypot_state,''), COALESCE(honeypot_evidence,'')
FROM assets
WHERE $1 = ANY(task_ids) AND (honeypot_score > 0 OR COALESCE(honeypot_state,'') <> '')
ORDER BY honeypot_score DESC, id DESC
LIMIT $2`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HoneypotAsset
	for rows.Next() {
		var h HoneypotAsset
		var urlv, domain, ip string
		var port *int
		if err := rows.Scan(&h.ID, &urlv, &domain, &ip, &port, &h.Score, &h.State, &h.Evidence); err != nil {
			return nil, err
		}
		switch {
		case urlv != "":
			h.Label = urlv
		case port != nil:
			host := domain
			if host == "" {
				host = ip
			}
			h.Label = fmt.Sprintf("%s:%d", host, *port)
		default:
			h.Label = domain
			if h.Label == "" {
				h.Label = ip
			}
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// NeighborSeed 取绕行推断需要的资产基础字段(URL / 域名 / IP)。
// 单独一个方法而不是复用 ListAssets：这里只读三列，调用点在工具热路径上。
type NeighborSeedRow struct {
	URL    string
	Domain string
	IP     string
}

func (s *AssetStore) NeighborSeed(assetID int64) (NeighborSeedRow, error) {
	var r NeighborSeedRow
	err := s.db.QueryRow(`SELECT COALESCE(url,''), COALESCE(domain,''), COALESCE(ip,'') FROM assets WHERE id=$1`, assetID).
		Scan(&r.URL, &r.Domain, &r.IP)
	return r, err
}

// RecordHostKey 记录一次 host key 观察，并返回「同一把 key 出现在多少台不同主机上」。
//
// 用途：蜜罐池/克隆集群最硬的破绽——几十台「不同主机」共用同一把 SSH host key。
// 表按 (fingerprint, ip) 唯一，重复观察只更新 last_seen。
func (s *AssetStore) RecordHostKey(fingerprint, ip string, port int, keyType string) (int, []string, error) {
	if fingerprint == "" || ip == "" {
		return 0, nil, nil
	}
	_, err := s.db.Exec(`
INSERT INTO honeypot_hostkeys (fingerprint, ip, port, key_type, first_seen, last_seen)
VALUES ($1, $2, $3, $4, now(), now())
ON CONFLICT (fingerprint, ip) DO UPDATE SET last_seen = now(), port = EXCLUDED.port,
  key_type = COALESCE(NULLIF(EXCLUDED.key_type,''), honeypot_hostkeys.key_type)`,
		fingerprint, ip, port, keyType)
	if err != nil {
		return 0, nil, err
	}
	rows, err := s.db.Query(`
SELECT ip FROM honeypot_hostkeys WHERE fingerprint = $1 ORDER BY first_seen LIMIT 20`, fingerprint)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err == nil {
			hosts = append(hosts, h)
		}
	}
	return len(hosts), hosts, rows.Err()
}
