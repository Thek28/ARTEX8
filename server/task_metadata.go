package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
)

const (
	maxTaskNameRunes           = 200
	maxTaskMetadataRequestSize = 16 << 10
)

// updateTaskMetadata changes list-only task metadata. It intentionally does not
// touch lifecycle state, scheduling, or the task's immutable description/goal.
func (s *Server) updateTaskMetadata(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	if _, ok := s.m.Task(taskID); !ok {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTaskMetadataRequestSize)
	var request struct {
		Name        *string `json:"name"`
		Pinned      *bool   `json:"pinned"`
		Remark      *string `json:"remark"`       // 备注，最多 2000 字；空串=清空
		WorkerCount *int    `json:"worker_count"` // 0=跟随全局；1-64=本任务并发数
	}
	if err := decode(r, &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "请求正文过大")
		} else {
			writeErr(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	if request.Name == nil && request.Pinned == nil && request.Remark == nil && request.WorkerCount == nil {
		writeErr(w, http.StatusBadRequest, "至少需要提供 name、pinned、remark 或 worker_count")
		return
	}
	if request.Remark != nil {
		r := strings.TrimSpace(*request.Remark)
		if utf8.RuneCountInString(r) > db.MaxTaskRemarkRunes {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("备注最多 %d 字", db.MaxTaskRemarkRunes))
			return
		}
		request.Remark = &r
	}
	if request.WorkerCount != nil {
		n := *request.WorkerCount
		if n < 0 || n > db.MaxTaskWorkerCount {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("并发数须在 0-%d 之间（0=跟随全局）", db.MaxTaskWorkerCount))
			return
		}
		request.WorkerCount = &n
	}
	if request.Name != nil {
		name := strings.TrimSpace(*request.Name)
		if name == "" {
			writeErr(w, http.StatusBadRequest, "任务名称不能为空")
			return
		}
		if utf8.RuneCountInString(name) > maxTaskNameRunes {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("任务名称最多 %d 个字符", maxTaskNameRunes))
			return
		}
		request.Name = &name
	}
	task, err := s.m.UpdateTaskMetadata(taskID, db.TaskPatch{Name: request.Name, Pinned: request.Pinned, Remark: request.Remark, WorkerCount: request.WorkerCount})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if task == nil {
		writeErr(w, http.StatusNotFound, "task not found")
		return
	}
	writeJSON(w, http.StatusOK, taskDTO(task, s.resolvedTaskStatus(task)))
}
