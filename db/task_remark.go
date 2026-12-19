package db

import (
	"fmt"
	"strings"
)

// 任务备注与每任务并发数的上限（与上游一致：备注 2000 字）。
const (
	MaxTaskRemarkRunes    = 2000
	MaxTaskWorkerCount    = 64
)

// SetTaskRemark 更新任务备注（空串 = 清空）。超长会被拒绝，由调用方转成 400。
func (d *DB) SetTaskRemark(id int64, remark string) error {
	if n := len([]rune(remark)); n > MaxTaskRemarkRunes {
		return fmt.Errorf("备注不能超过 %d 字（当前 %d）", MaxTaskRemarkRunes, n)
	}
	_, err := d.Exec(`UPDATE tasks SET remark=$2, updated_at=now() WHERE id=$1`, id, remark)
	return err
}

// SetTaskWorkerCount 设置本任务的 worker 并发数。0 = 跟随全局设置。
func (d *DB) SetTaskWorkerCount(id int64, n int) error {
	if n < 0 || n > MaxTaskWorkerCount {
		return fmt.Errorf("并发数须在 0-%d 之间", MaxTaskWorkerCount)
	}
	_, err := d.Exec(`UPDATE tasks SET worker_count=$2, updated_at=now() WHERE id=$1`, id, n)
	return err
}

// EffectiveWorkerCount 返回任务实际使用的并发数：任务级 >0 用它，否则用 global。
func (t *Task) EffectiveWorkerCount(global int) int {
	if t == nil {
		return global
	}
	if t.WorkerCount > 0 {
		return t.WorkerCount
	}
	if global < 1 {
		return 1
	}
	return global
}

// RemarkPreview 把备注压成单行，供列表页显示。
func (t *Task) RemarkPreview(max int) string {
	if t == nil {
		return ""
	}
	r := strings.Join(strings.Fields(t.Remark), " ")
	if max > 0 && len([]rune(r)) > max {
		r = string([]rune(r)[:max]) + "…"
	}
	return r
}

// derefStr / derefInt 把可选指针摊平成 SQL 参数（nil → 零值）。
// CASE WHEN $n::boolean THEN $m ELSE col END 的模式里，$m 必须有值。
func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
