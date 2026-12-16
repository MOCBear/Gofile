package server

import (
	"errors"
	"net/http"
	"os"
)

// handleProfileReconnect 重新连接已保存的远程文件或 MySQL 位置。
// subscription 类型不支持重连，而是通过下载任务按节点建立临时连接。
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

// handleProfileDelete 删除已保存的配置与钥匙串凭据，并断开当前连接。
// 订阅类型即使只存在于内存（无 profiles 记录）也必须从 downloadNetwork 移除，
// 因此 `os.ErrNotExist` 被视为可忽略的“没有持久化记录”，而不是请求失败。
func (s *Server) handleProfileDelete(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if kind != profileRemote && kind != profileMySQL && kind != profileSubscription {
		writeError(w, errors.New("保存的位置类型无效"), http.StatusBadRequest)
		return
	}
	identifier := r.PathValue("id")
	if kind == profileSubscription {
		// 订阅内容可能只保存在内存（钥匙串不可用或内容超限），此时没有 profiles 记录。
		// 不能因为删除记录返回 404 就跳过内存中的订阅清理，否则该订阅直到重启都无法移除。
		if err := s.removeProfile(kind, identifier); err != nil && !errors.Is(err, os.ErrNotExist) {
			writeError(w, err, errorStatus(err))
			return
		}
		s.downloadNetwork.Remove(identifier)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := s.removeProfile(kind, identifier); err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	switch kind {
	case profileRemote:
		_ = s.remotes.Disconnect(identifier)
	case profileMySQL:
		_ = s.mysql.Disconnect(identifier)
	}
	w.WriteHeader(http.StatusNoContent)
}
