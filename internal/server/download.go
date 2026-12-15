package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"gofile/internal/downloader"
)

func (s *Server) handleDownloadCreate(w http.ResponseWriter, r *http.Request) {
	var req downloader.Request
	if !decodeJSON(w, r, &req) {
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	req.Destination = strings.TrimSpace(req.Destination)
	req.Name = strings.TrimSpace(req.Name)
	if err := downloader.Validate(req); err != nil {
		writeError(w, err, http.StatusBadRequest)
		return
	}
	secretRef := ""
	if req.Network.Mode == "manual" {
		reference, _, err := s.secrets.Put("download-proxy", req.Network.ProxyURL)
		if err != nil {
			writeError(w, errors.New("无法保存代理凭据"), http.StatusInternalServerError)
			return
		}
		secretRef = reference
		req.Network.SecretRef = reference
		req.Network.ProxyURL = ""
	}
	destination, err := s.store.Stat(req.Destination)
	if err != nil {
		_ = s.secrets.Delete(secretRef)
		writeError(w, err, errorStatus(err))
		return
	}
	if !destination.Directory {
		_ = s.secrets.Delete(secretRef)
		writeError(w, errors.New("目标不是目录"), http.StatusBadRequest)
		return
	}
	task, taskErr := s.tasks.Enqueue("download", "排队等待下载", func(ctx context.Context, taskID string) error {
		defer s.secrets.Delete(secretRef)
		connection, err := s.downloadNetwork.Connect(ctx, req.Network)
		if err != nil {
			return publicTaskError(err)
		}
		defer connection.Close()
		req.Connection = connection
		err = downloader.DownloadWithCache(ctx, s.store, req, s.maxDownloadBytes, s.downloadCacheDir, func(message string, percent float64) {
			s.tasks.Update(taskID, message, percent)
		})
		if err != nil {
			slog.Error("download task failed", "taskID", taskID, "error", err)
		}
		return publicTaskError(err)
	})
	if taskErr != nil {
		_ = s.secrets.Delete(secretRef)
		writeError(w, taskErr, http.StatusTooManyRequests)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"taskID": task.ID})
}
