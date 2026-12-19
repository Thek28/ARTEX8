package server

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
)

// deployConfig 是随包分发的「部署者配置」快照。
//
// 由 packaging/export-deploy-config.sql 从部署者本机导出，打包时放进
// <root>/app/data/deploy-defaults.json，程序首次启动时导入一次。
//
// 为什么必须由程序来做（而不是安装脚本）：脚本执行时 artex 库与 schema 都还不存在，
// 连不上库。放到 server.New 里则是「表刚建好」的时机，和 autoBindLocalTools 同理。
//
// 刻意不带的东西见导出脚本头部注释：auth.*、迁移标记 (*_v[0-9])、
// python_interpreter、代理口令、llm_profiles、tools 等。
type deployConfig struct {
	SchemaVersion int `json:"schema_version"`
	Armor         struct {
		Enabled      string `json:"enabled"`
		ActivePreset string `json:"active_preset"`
		Presets      []struct {
			Name string `json:"name"`
			Text string `json:"text"`
		} `json:"presets"`
		AgentSwitches map[string]string `json:"agent_switches"`
	} `json:"armor"`
	Settings       map[string]string `json:"settings"`
	InterceptRules []struct {
		Name           string `json:"name"`
		Enabled        bool   `json:"enabled"`
		Priority       int    `json:"priority"`
		MatchTarget    string `json:"match_target"`
		MatchType      string `json:"match_type"`
		Pattern        string `json:"pattern"`
		Action         string `json:"action"`
		Message        string `json:"message"`
		TimeoutEnabled bool   `json:"timeout_enabled"`
		TimeoutSeconds int    `json:"timeout_seconds"`
		TimeoutAction  string `json:"timeout_action"`
		Builtin        bool   `json:"builtin"`
	} `json:"intercept_rules"`
	AgentPrompts map[string]string `json:"agent_prompts"`
	// 资产级拦截规则（.gov / .edu 这类按域名特征拦的）。同样是 schema 会 seed
	// 一批、部署者可能全删掉，所以也要做「快照为准」的全量对齐。
	AssetInterceptRules []struct {
		Enabled bool   `json:"enabled"`
		Kind    string `json:"kind"`
		Pattern string `json:"pattern"`
		Note    string `json:"note"`
		Builtin bool   `json:"builtin"`
	} `json:"asset_intercept_rules"`
	Agents map[string]struct {
		Enabled            bool   `json:"enabled"`
		MaxTurns           int    `json:"max_turns"`
		RunSeconds         int    `json:"run_seconds"`
		WebSearch          bool   `json:"web_search"`
		InteractiveShell   bool   `json:"interactive_shell"`
		TriggerRunMode     string `json:"trigger_run_mode"`
		TriggerMergeMode   string `json:"trigger_merge_mode"`
		TriggerMaxParallel int    `json:"trigger_max_parallel"`
	} `json:"agents"`
	TaskTemplates []map[string]any `json:"task_templates"`
}

const deployConfigAppliedKey = "deploy_defaults_applied"

// seedDeployDefaults 首次启动时导入随包的部署者配置。
//
// 幂等：导入成功后写 settings['deploy_defaults_applied']，之后不再执行 ——
// 否则每次重启都会把用户在界面上改过的配置冲回部署者的值。
func (s *Server) seedDeployDefaults() {
	if s.m == nil || s.m.pg == nil {
		return
	}
	pg := s.m.pg

	// 已经导入过就退出
	var applied string
	if err := pg.QueryRow(`SELECT value FROM settings WHERE key=$1`, deployConfigAppliedKey).Scan(&applied); err == nil && applied != "" {
		return
	}

	path := filepath.Join(s.m.dir, "deploy-defaults.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return // 没随包带配置就静默跳过（普通用户自己装的场景）
	}
	var cfg deployConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Printf("[seed-defaults] %s 解析失败，跳过: %v", path, err)
		return
	}

	// ── 1. 破甲预设（按 name 判重，id 让 DB 自己生成）────────────────────────
	presetIDByName := map[string]int64{}
	for _, p := range cfg.Armor.Presets {
		var id int64
		err := pg.QueryRow(`SELECT id FROM armor_presets WHERE name=$1 ORDER BY id LIMIT 1`, p.Name).Scan(&id)
		if err == nil {
			if _, e := pg.Exec(`UPDATE armor_presets SET text=$2, updated_at=now() WHERE id=$1`, id, p.Text); e != nil {
				log.Printf("[seed-defaults] 更新破甲预设 %q 失败: %v", p.Name, e)
			}
			presetIDByName[p.Name] = id
		} else {
			if e := pg.QueryRow(`INSERT INTO armor_presets (name, text) VALUES ($1,$2) RETURNING id`, p.Name, p.Text).Scan(&id); e != nil {
				log.Printf("[seed-defaults] 插入破甲预设 %q 失败: %v", p.Name, e)
				continue
			}
			presetIDByName[p.Name] = id
		}
	}

	// ── 2. settings（白名单，直接覆盖）───────────────────────────────────────
	upsertSetting := func(k, v string) {
		if _, err := pg.Exec(`INSERT INTO settings (key, value) VALUES ($1,$2)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
			log.Printf("[seed-defaults] 写 settings[%s] 失败: %v", k, err)
		}
	}
	for k, v := range cfg.Settings {
		upsertSetting(k, v)
	}
	if cfg.Armor.Enabled != "" {
		upsertSetting("armor_enabled", cfg.Armor.Enabled)
	}
	for k, v := range cfg.Armor.AgentSwitches {
		upsertSetting("armor.agent."+k, v)
	}
	// 激活预设按 name 重新定位（新库里 id 不同）
	if id, ok := presetIDByName[cfg.Armor.ActivePreset]; ok {
		upsertSetting("armor_preset_active", itoa(id))
	}

	// ── 3. 拦截规则：同步成快照的样子（含删除差异）────────────────────────────
	//
	// 只做 upsert 不够：schema 会 seed 一批「破坏性操作防护」（rm -rf / mkfs /
	// DROP TABLE 等）。部署者在本机把那些删掉了，如果这里只补不删，目标机器就会
	// 比部署者多出二十来条规则 —— 表现就是"朋友的拦截规则跟我这边不一样"。
	//
	// 所以按 (name, pattern) 作为身份做全量对齐：快照有的插入/更新，没有的删除。
	keep := make(map[string]bool, len(cfg.InterceptRules))
	for _, r := range cfg.InterceptRules {
		keep[r.Name+"\x00"+r.Pattern] = true
	}
	for _, r := range cfg.InterceptRules {
		var exist int64
		err := pg.QueryRow(`SELECT id FROM intercept_rules WHERE name=$1 AND pattern=$2 LIMIT 1`, r.Name, r.Pattern).Scan(&exist)
		if err == nil {
			if _, e := pg.Exec(`UPDATE intercept_rules
				SET enabled=$2, priority=$3, match_target=$4, match_type=$5, action=$6, message=$7,
				    timeout_enabled=$8, timeout_seconds=$9, timeout_action=$10, updated_at=now()
				WHERE id=$1`,
				exist, r.Enabled, r.Priority, r.MatchTarget, r.MatchType, r.Action, r.Message,
				r.TimeoutEnabled, r.TimeoutSeconds, r.TimeoutAction); e != nil {
				log.Printf("[seed-defaults] 更新拦截规则 %q 失败: %v", r.Name, e)
			}
			continue
		}
		if _, e := pg.Exec(`INSERT INTO intercept_rules
			(name, enabled, priority, match_target, match_type, pattern, action, message,
			 timeout_enabled, timeout_seconds, timeout_action, builtin)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			r.Name, r.Enabled, r.Priority, r.MatchTarget, r.MatchType, r.Pattern, r.Action, r.Message,
			r.TimeoutEnabled, r.TimeoutSeconds, r.TimeoutAction, r.Builtin); e != nil {
			log.Printf("[seed-defaults] 插入拦截规则 %q 失败: %v", r.Name, e)
		}
	}
	// 删掉快照里没有的（schema 多 seed 的那些）
	type ruleIdent struct {
		id            int64
		name, pattern string
	}
	rows, qerr := pg.Query(`SELECT id, name, pattern FROM intercept_rules`)
	dropCount := 0
	if qerr == nil {
		var toDrop []int64
		for rows.Next() {
			var r ruleIdent
			if err := rows.Scan(&r.id, &r.name, &r.pattern); err != nil {
				continue
			}
			if !keep[r.name+"\x00"+r.pattern] {
				toDrop = append(toDrop, r.id)
			}
		}
		rows.Close()
		for _, id := range toDrop {
			if _, e := pg.Exec(`DELETE FROM intercept_rules WHERE id=$1`, id); e == nil {
				dropCount++
			}
		}
	}

	// ── 3.5 资产级拦截规则：同一套「快照为准」逻辑 ──────────────────────────
	// schema 会 seed .gov / .gov.cn / .edu / .edu.cn 四条；部署者在本机把它们全删了，
	// 如果这里不删，目标机器就会比部署者多出这四条。
	assetKeep := make(map[string]bool, len(cfg.AssetInterceptRules))
	for _, r := range cfg.AssetInterceptRules {
		assetKeep[r.Kind+"\x00"+r.Pattern] = true
	}
	for _, r := range cfg.AssetInterceptRules {
		var exist int64
		if err := pg.QueryRow(`SELECT id FROM asset_intercept_rules WHERE kind=$1 AND pattern=$2 LIMIT 1`,
			r.Kind, r.Pattern).Scan(&exist); err == nil {
			if _, e := pg.Exec(`UPDATE asset_intercept_rules SET enabled=$2, note=$3, updated_at=now() WHERE id=$1`,
				exist, r.Enabled, r.Note); e != nil {
				log.Printf("[seed-defaults] 更新资产规则 %q 失败: %v", r.Pattern, e)
			}
			continue
		}
		if _, e := pg.Exec(`INSERT INTO asset_intercept_rules (enabled, kind, pattern, note, builtin)
			VALUES ($1,$2,$3,$4,$5)`, r.Enabled, r.Kind, r.Pattern, r.Note, r.Builtin); e != nil {
			log.Printf("[seed-defaults] 插入资产规则 %q 失败: %v", r.Pattern, e)
		}
	}
	assetDrop := 0
	if arows, aerr := pg.Query(`SELECT id, kind, pattern FROM asset_intercept_rules`); aerr == nil {
		var toDrop []int64
		for arows.Next() {
			var id int64
			var kind, pattern string
			if err := arows.Scan(&id, &kind, &pattern); err != nil {
				continue
			}
			if !assetKeep[kind+"\x00"+pattern] {
				toDrop = append(toDrop, id)
			}
		}
		arows.Close()
		for _, id := range toDrop {
			if _, e := pg.Exec(`DELETE FROM asset_intercept_rules WHERE id=$1`, id); e == nil {
				assetDrop++
			}
		}
	}

	// ── 4. agent 配置字段 ────────────────────────────────────────────────────
	for key, a := range cfg.Agents {
		if _, err := pg.Exec(`UPDATE agents SET
				enabled=$2, max_turns=$3, run_seconds=$4, web_search=$5, interactive_shell=$6,
				trigger_run_mode=NULLIF($7,''), trigger_merge_mode=NULLIF($8,''), trigger_max_parallel=$9,
				updated_at=now()
			WHERE key=$1`,
			key, a.Enabled, a.MaxTurns, a.RunSeconds, a.WebSearch, a.InteractiveShell,
			a.TriggerRunMode, a.TriggerMergeMode, a.TriggerMaxParallel); err != nil {
			log.Printf("[seed-defaults] 更新 agent %q 配置失败: %v", key, err)
		}
	}

	// ── 5. agent 当前提示词（插新版本并指过去，保留 schema 的初始版本可回退）────
	promptCount := 0
	for key, text := range cfg.AgentPrompts {
		if text == "" {
			continue
		}
		var agentID int64
		if err := pg.QueryRow(`SELECT id FROM agents WHERE key=$1`, key).Scan(&agentID); err != nil {
			continue
		}
		var newID int64
		if err := pg.QueryRow(`INSERT INTO agent_prompts (agent_id, version, template_text, note, updated_by)
			SELECT $1, coalesce(max(version),0)+1, $2, '部署者配置导入', 'deploy-defaults'
			FROM agent_prompts WHERE agent_id=$1
			RETURNING id`, agentID, text).Scan(&newID); err != nil {
			log.Printf("[seed-defaults] 导入 %q 提示词失败: %v", key, err)
			continue
		}
		if _, err := pg.Exec(`UPDATE agents SET current_prompt_id=$2, updated_at=now() WHERE id=$1`, agentID, newID); err == nil {
			promptCount++
		}
	}

	// ── 6. 任务模板（按 name 判重）───────────────────────────────────────────
	// task_templates 有 NOT NULL 的 nkey / intercept_rules 两列，导入时补上默认值，
	// 否则会违反约束（新版 schema 比导出脚本假设的字段多）。
	for _, t := range cfg.TaskTemplates {
		name, _ := t["name"].(string)
		if name == "" {
			continue
		}
		var exist int64
		if err := pg.QueryRow(`SELECT id FROM task_templates WHERE name=$1 LIMIT 1`, name).Scan(&exist); err == nil {
			continue
		}
		nkey := name
		if v, ok := t["nkey"].(string); ok && v != "" {
			nkey = v
		}
		if _, err := pg.Exec(`INSERT INTO task_templates (name, nkey, description, goal, intercept_rules)
			VALUES ($1, $2, $3, $4, '[]'::jsonb)`,
			name, nkey, strOf(t["description"]), strOf(t["goal"])); err != nil {
			log.Printf("[seed-defaults] 插入任务模板 %q 失败: %v", name, err)
		}
	}

	// 标记已导入
	upsertSetting(deployConfigAppliedKey, "1")
	log.Printf("[seed-defaults] 已导入部署者配置：破甲 %d 套 / 拦截规则 %d 条（删 %d） / 资产规则 %d 条（删 %d） / 提示词 %d 个 agent / settings %d 条",
		len(presetIDByName), len(cfg.InterceptRules), dropCount, len(cfg.AssetInterceptRules), assetDrop, promptCount, len(cfg.Settings))
}

// itoa 小型整数转字符串（避免为了这一处引入 strconv）。
func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}
