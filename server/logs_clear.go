package server

import "net/http"

// clearLogs 清空服务端日志。
//
//	DELETE /api/logs
//
// 同时清 DB（server_logs）和内存环（logSink.ring）—— 只清其中一个的话，
// 前端切走再回来还能从另一处把旧日志捞出来。
func (s *Server) clearLogs(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	n, err := pg.ClearServerLogs()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	logSink.ClearRing()
	writeJSON(w, 200, map[string]any{"deleted": n})
}
