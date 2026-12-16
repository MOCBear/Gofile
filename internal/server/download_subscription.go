package server

import (
	"net/http"
	"strings"
)

type downloadSubscriptionRequest struct {
	URL string `json:"url"`
}

// handleDownloadCore 查询完整订阅核心的安装状态（GET）或触发安装（POST）。
// 安装过程会下载、校验并原子写入核心可执行文件。
func (s *Server) handleDownloadCore(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.proxyCore.Status())
	case http.MethodPost:
		if err := s.proxyCore.Install(r.Context(), nil); err != nil {
			writeError(w, err, http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, s.proxyCore.Status())
	default:
		methodNotAllowed(w)
	}
}

// handleDownloadSubscriptions 列出已保存的订阅（GET），或导入新订阅（POST）。
func (s *Server) handleDownloadSubscriptions(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.downloadNetwork.List())
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	s.handleDownloadSubscriptionImport(w, r)
}

// handleDownloadSubscriptionImport 解析并拉取订阅地址，返回清洗后的节点摘要；
// 订阅原文只在钥匙串/内存中保存，不会返回给前端。
func (s *Server) handleDownloadSubscriptionImport(w http.ResponseWriter, r *http.Request) {
	var req downloadSubscriptionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	subscription, err := s.downloadNetwork.Import(r.Context(), strings.TrimSpace(req.URL))
	if err != nil {
		writeError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, subscription)
}
