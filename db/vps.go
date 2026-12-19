package db

import (
	"database/sql"
	"strings"
	"time"
)

// 红队 VPS（跳板 / 监听宿主）—— 二开新增。
//
// 设计要点（与产品说明一一对应）：
//   - SSH 私钥平台托管：私钥只存本表，**绝不**进模型上下文；对外接口一律掩码返回。
//   - 登记后可被 worker / 渗透测试 / 内网横向 经 vps_exec 工具调用（绑定由 server 侧 seed）。
//   - 回调/监听地址优先用 VPS：prefer_callback=true 的那台（没有则第一台启用的）作为回连主机。
type VPSHost struct {
	ID             int64
	Kind           string // ssh（跳板/监听宿主，vps_exec 用）| socks5（出口代理）
	SocksUser      string // SOCKS5 账号
	SocksPassword  string // SOCKS5 口令（平台托管；接口不回传）
	PreferEgress   bool   // 出口优先：把它当全局出口代理
	Label          string
	Host           string
	Port           int
	User           string
	SSHKey         string // 私钥原文（平台托管；接口不回传）
	SSHPassword    string // 登录口令（平台托管；接口不回传）。与私钥二选一，都填则优先私钥
	KeyPath        string // 或：平台本机上的密钥文件路径（与 SSHKey 二选一）
	Note           string
	PreferCallback bool
	Enabled        bool
	LastCheckAt    time.Time
	LastCheckOK    bool
	LastCheckMsg   string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

const vpsCols = `id, kind, socks_user, socks_password, prefer_egress,
	label, host, port, user_name, ssh_key, ssh_password, key_path, note,
	prefer_callback, enabled, last_check_at, last_check_ok, last_check_msg, created_at, updated_at`

func scanVPS(sc interface{ Scan(...any) error }) (*VPSHost, error) {
	var v VPSHost
	if err := sc.Scan(&v.ID, &v.Kind, &v.SocksUser, &v.SocksPassword, &v.PreferEgress,
		&v.Label, &v.Host, &v.Port, &v.User, &v.SSHKey, &v.SSHPassword, &v.KeyPath, &v.Note,
		&v.PreferCallback, &v.Enabled, &v.LastCheckAt, &v.LastCheckOK, &v.LastCheckMsg, &v.CreatedAt, &v.UpdatedAt); err != nil {
		return nil, err
	}
	return &v, nil
}

// ListVPS returns every registered VPS, callback-preferred first then by id.
func (d *DB) ListVPS() ([]*VPSHost, error) {
	rows, err := d.Query(`SELECT ` + vpsCols + ` FROM vps_hosts ORDER BY prefer_callback DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*VPSHost
	for rows.Next() {
		v, err := scanVPS(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetVPS returns one row by id (nil, nil when missing).
func (d *DB) GetVPS(id int64) (*VPSHost, error) {
	v, err := scanVPS(d.QueryRow(`SELECT `+vpsCols+` FROM vps_hosts WHERE id=$1`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return v, err
}

// FindVPS 按「id 字符串 / 名称 / 主机名」定位一台（vps_exec 的 vps 参数用），
// 空字符串时只有唯一一台才返回它。
func (d *DB) FindVPS(ref string) (*VPSHost, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		rows, err := d.ListVPS()
		if err != nil {
			return nil, err
		}
		live := make([]*VPSHost, 0, len(rows))
		for _, r := range rows {
			if r.Enabled {
				live = append(live, r)
			}
		}
		if len(live) == 1 {
			return live[0], nil
		}
		return nil, nil
	}
	if id, ok := parseInt64(ref); ok {
		if v, err := d.GetVPS(id); err != nil || v != nil {
			return v, err
		}
	}
	v, err := scanVPS(d.QueryRow(`SELECT `+vpsCols+` FROM vps_hosts WHERE enabled AND (label=$1 OR host=$1)
ORDER BY prefer_callback DESC, id LIMIT 1`, ref))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return v, err
}

func parseInt64(s string) (int64, bool) {
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if s == "" {
		return 0, false
	}
	return n, true
}

// CreateVPS inserts a row and returns it.
func (d *DB) CreateVPS(v *VPSHost) (*VPSHost, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO vps_hosts
(kind, socks_user, socks_password, prefer_egress,
 label, host, port, user_name, ssh_key, ssh_password, key_path, note, prefer_callback, enabled)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING id`,
		v.Kind, v.SocksUser, v.SocksPassword, v.PreferEgress,
		v.Label, v.Host, v.Port, v.User, v.SSHKey, v.SSHPassword, v.KeyPath, v.Note, v.PreferCallback, v.Enabled).Scan(&id)
	if err != nil {
		return nil, err
	}
	return d.GetVPS(id)
}

// UpdateVPS 覆盖式更新一行（ssh_key / ssh_password 为空表示「保留原值」：
// 掩码回传时不该把已托管的凭据清掉）。
func (d *DB) UpdateVPS(v *VPSHost) (*VPSHost, error) {
	_, err := d.Exec(`UPDATE vps_hosts SET
kind=$2, socks_user=$3, prefer_egress=$4,
label=$5, host=$6, port=$7, user_name=$8, key_path=$9, note=$10, prefer_callback=$11, enabled=$12,
ssh_key = CASE WHEN $13 = '' THEN ssh_key ELSE $13 END,
ssh_password = CASE WHEN $14 = '' THEN ssh_password ELSE $14 END,
socks_password = CASE WHEN $15 = '' THEN socks_password ELSE $15 END,
updated_at = now()
WHERE id=$1`,
		v.ID, v.Kind, v.SocksUser, v.PreferEgress,
		v.Label, v.Host, v.Port, v.User, v.KeyPath, v.Note, v.PreferCallback, v.Enabled,
		v.SSHKey, v.SSHPassword, v.SocksPassword)
	if err != nil {
		return nil, err
	}
	return d.GetVPS(v.ID)
}

// DeleteVPS removes one row.
func (d *DB) DeleteVPS(id int64) error {
	_, err := d.Exec(`DELETE FROM vps_hosts WHERE id=$1`, id)
	return err
}

// SetVPSCheck records the last connectivity probe result.
func (d *DB) SetVPSCheck(id int64, ok bool, msg string) error {
	_, err := d.Exec(`UPDATE vps_hosts SET last_check_at=now(), last_check_ok=$2, last_check_msg=$3, updated_at=now()
WHERE id=$1`, id, ok, msg)
	return err
}

// PreferredEgressVPS 返回「该被用作全局出口代理」的那台：启用的 SOCKS5 里勾了
// prefer_egress 的（没有勾就退到第一台启用的 SOCKS5）；没有可用 SOCKS5 时 ok=false。
func (d *DB) PreferredEgressVPS() (*VPSHost, bool) {
	var v *VPSHost
	var err error
	v, err = scanVPS(d.QueryRow(`SELECT `+vpsCols+` FROM vps_hosts
WHERE enabled AND kind='socks5' AND prefer_egress ORDER BY id LIMIT 1`))
	if err == nil && v != nil {
		return v, true
	}
	v, err = scanVPS(d.QueryRow(`SELECT `+vpsCols+` FROM vps_hosts WHERE enabled AND kind='socks5' ORDER BY id LIMIT 1`))
	if err == nil && v != nil {
		return v, true
	}
	return nil, false
}

// PreferredVPSHost 返回「回连地址该优先用的那台」：prefer_callback 且启用的；没有再退到
// 第一台启用的；一台都没有时 ok=false（调用方回落到 config.callback_addr）。
func (d *DB) PreferredVPSHost() (*VPSHost, bool) {
	var v *VPSHost
	var err error
	v, err = scanVPS(d.QueryRow(`SELECT ` + vpsCols + ` FROM vps_hosts
WHERE enabled AND prefer_callback ORDER BY id LIMIT 1`))
	if err == nil && v != nil {
		return v, true
	}
	v, err = scanVPS(d.QueryRow(`SELECT ` + vpsCols + ` FROM vps_hosts WHERE enabled ORDER BY id LIMIT 1`))
	if err == nil && v != nil {
		return v, true
	}
	return nil, false
}
