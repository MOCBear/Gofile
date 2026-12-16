package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"gofile/internal/downloader"
)

// handleDownloadCreate 校验下载请求、保存手动代理凭据并把下载任务入队。
//
// 手动代理 URL 会先存入 secrets，请求中只保留 SecretRef；目标目录必须存在且是
// 目录。任务真正执行时再建立网络连接，结束或失败时 defer 删除临时凭据。
// 入队失败会立即清理刚保存的凭据，避免残留钥匙串条目。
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
