package server

import (
	"net/http"
	"strings"
)

type downloadSubscriptionRequest struct {
	URL string `json:"url"`
}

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
