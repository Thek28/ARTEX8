package db

// ClearServerLogs 删除全部服务端日志。
//
// 只删 server_logs；审计相关的表（intercept_pending / llm_usage）不动 ——
// 那些是业务记录，不是运行日志。
func (d *DB) ClearServerLogs() (int64, error) {
	res, err := d.Exec(`DELETE FROM server_logs`)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}
