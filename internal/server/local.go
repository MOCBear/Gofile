package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gofile/internal/fsstore"
)

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, nextCursor, err := s.store.ListPage(r.Context(), r.URL.Query().Get("path"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": r.URL.Query().Get("path"), "entries": entries, "nextCursor": nextCursor, "hasMore": nextCursor != ""})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := s.store.Search(r.Context(), r.URL.Query().Get("path"), r.URL.Query().Get("q"), limit)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "query": r.URL.Query().Get("q")})
}

func (s *Server) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" || !utf8.ValidString(query) || utf8.RuneCountInString(query) > 256 {
		writeError(w, errors.New("全局搜索查询为空、无效或过长"), http.StatusBadRequest)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, errors.New("当前服务不支持流式搜索"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	encoder := json.NewEncoder(w)
	err := s.store.GlobalSearch(ctx, query, 100, func(batch fsstore.FuzzyBatch) error {
		if err := encoder.Encode(batch); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	})
	if err != nil && ctx.Err() == nil {
		_ = encoder.Encode(map[string]any{"error": publicError(err, errorStatus(err)), "complete": false})
		flusher.Flush()
	}
}

func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	switch r.Method {
	case http.MethodGet:
		s.serveLocalFile(w, r, rel)
	case http.MethodPut:
		overwrite := r.URL.Query().Get("overwrite") == "true"
		body := http.MaxBytesReader(w, r.Body, s.maxUploadBytes)
		if err := s.store.Write(rel, body, overwrite); err != nil {
			writeError(w, err, errorStatus(err))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		if err := s.store.Delete([]string{rel}); err != nil {
			writeError(w, err, errorStatus(err))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) serveLocalFile(w http.ResponseWriter, r *http.Request, rel string) {
	file, entry, err := s.store.Open(rel)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	defer file.Close()
	contentType := entry.MIME
	ext := strings.ToLower(path.Ext(entry.Name))
	if strings.HasPrefix(contentType, "text/") || ext == ".json" || ext == ".js" || ext == ".css" || ext == ".xml" || ext == ".html" || ext == ".svg" {
		contentType = "text/plain; charset=utf-8"
	}
	if contentType == "" || contentType == "application/octet-stream" {
		contentType = mime.TypeByExtension(ext)
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	disposition := "inline"
	if r.URL.Query().Get("download") == "1" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", contentDisposition(disposition, entry.Name))
	http.ServeContent(w, r, entry.Name, entry.ModTime, file)
}

func contentDisposition(disposition, name string) string {
	fallback := strings.NewReplacer("\\", "_", "\"", "_", "\r", "_", "\n", "_").Replace(name)
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disposition, fallback, url.PathEscape(name))
}

type operationRequest struct {
	Action      string   `json:"action"`
	Path        string   `json:"path"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	Paths       []string `json:"paths"`
	Destination string   `json:"destination"`
	Conflict    string   `json:"conflict"`
}

func (s *Server) handleOperation(w http.ResponseWriter, r *http.Request) {
	var req operationRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	var err error
	switch req.Action {
	case "mkdir":
		err = s.store.Mkdir(req.Path)
	case "create":
		err = s.store.CreateFile(req.Path)
	case "rename":
		err = s.store.Rename(req.From, req.To)
	case "delete":
		err = s.store.Delete(req.Paths)
	case "copy", "move":
		task, taskErr := s.tasks.Enqueue(req.Action, "准备处理文件", func(ctx context.Context, taskID string) error {
			move := req.Action == "move"
			err := s.store.Transfer(ctx, req.Paths, req.Destination, req.Conflict, move, func(done int) {
				s.tasks.Update(taskID, fmt.Sprintf("已处理 %d/%d 项", done, len(req.Paths)), float64(done)/float64(len(req.Paths))*100)
			})
			if err != nil {
				slog.Error("file transfer task failed", "taskID", taskID, "error", err)
			}
			return publicTaskError(err)
		})
		if taskErr != nil {
			writeError(w, taskErr, http.StatusTooManyRequests)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"taskID": task.ID})
		return
	default:
		writeError(w, fmt.Errorf("未知文件操作"), http.StatusBadRequest)
		return
	}
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
