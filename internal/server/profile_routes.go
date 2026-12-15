package server

import (
	"errors"
	"net/http"
)

func (s *Server) handleProfileReconnect(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if kind != profileRemote && kind != profileMySQL {
		writeError(w, errors.New("保存的位置类型无效"), http.StatusBadRequest)
		return
	}
	if kind == profileMySQL && !s.mysqlEnabled(w) {
		return
	}
	info, err := s.reconnectProfile(kind, r.PathValue("id"))
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleProfileDelete(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if kind != profileRemote && kind != profileMySQL && kind != profileSubscription {
		writeError(w, errors.New("保存的位置类型无效"), http.StatusBadRequest)
		return
	}
	if err := s.removeProfile(kind, r.PathValue("id")); err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	switch kind {
	case profileRemote:
		_ = s.remotes.Disconnect(r.PathValue("id"))
	case profileMySQL:
		_ = s.mysql.Disconnect(r.PathValue("id"))
	case profileSubscription:
		s.downloadNetwork.Remove(r.PathValue("id"))
	}
	w.WriteHeader(http.StatusNoContent)
}
