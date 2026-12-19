package db

import (
	"fmt"
	"strings"
)

// ClearInterceptHistory 删除审批历史。
//
// 只删已决记录（status <> 'pending'）：正在等人工处理的审批必须留着，
// 否则界面上的「待审批」会突然消失、调用方永远等不到结果。
//
// keepSince 非零时只删这之前的记录，用于「清理 N 天前的记录」这种用法。
func (d *DB) ClearInterceptHistory(keepSince *string) (int64, error) {
	conds := []string{"status <> 'pending'"}
	args := []any{}

	if keepSince != nil && strings.TrimSpace(*keepSince) != "" {
		args = append(args, strings.TrimSpace(*keepSince))
		conds = append(conds, fmt.Sprintf("created_at < $%d::timestamptz", len(args)))
	}

	q := "DELETE FROM intercept_pending WHERE " + strings.Join(conds, " AND ")
	res, err := d.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}
