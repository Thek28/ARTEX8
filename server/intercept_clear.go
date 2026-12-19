package server

import (
	"net/http"
)

// interceptClearHistory 清空审批记录。
//
//	DELETE /api/intercept/history            清空全部已决记录
//	DELETE /api/intercept/history?before=RFC3339  只清这个时间之前的
//
// 只删 status <> 'pending' 的行：正在等人工审批的必须留着，
// 删掉会让等待方永远挂住。返回实际删除条数，前端据此提示。
func (s *Server) interceptClearHistory(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var before *string
	if v := r.URL.Query().Get("before"); v != "" {
		before = &v
	}
	n, err := pg.ClearInterceptHistory(before)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n})
}
