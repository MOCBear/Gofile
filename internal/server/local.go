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

// handleList 返回分页目录列表；游标与页大小由前端传入。
func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, nextCursor, err := s.store.ListPage(r.Context(), r.URL.Query().Get("path"), r.URL.Query().Get("cursor"), limit)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": r.URL.Query().Get("path"), "entries": entries, "nextCursor": nextCursor, "hasMore": nextCursor != ""})
}

// handleSearch 在指定目录内做有界模糊搜索（默认最多 200 条）。
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := s.store.Search(r.Context(), r.URL.Query().Get("path"), r.URL.Query().Get("q"), limit)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "query": r.URL.Query().Get("q")})
}

// handleGlobalSearch 以 NDJSON 流式返回全局搜索批次，查询限制 256 个 rune、
// 总时长限制 15 秒。响应一旦开始写出错误就在流内以 {"error":...} 表示；
// 客户端断开连接会取消遍历。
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

// handleFile 处理本地文件 GET（下载/预览）、PUT（上传或覆盖）与 DELETE。
// PUT 的请求体受 maxUploadBytes 限制；overwrite=true 时使用临时文件原子替换。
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

// serveLocalFile 把本地文件作为流式响应返回。
//
// 安全处理：文本/代码/HTML/SVG 等类型强制以 text/plain 返回，避免在浏览器中
// 以 HTML/脚本执行；Content-Disposition 对文件名做转义并同时提供 RFC 5987
// 的 UTF-8 编码名；download=1 时强制附件下载。内容部分交给 http.ServeContent
// 处理 Range、If-Modified-Since 等语义。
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

// contentDisposition 生成 Content-Disposition 头。ASCII 回退名替换引号/反斜杠/
// 换行，UTF-8 原名通过 filename* 传输，防止响应头注入。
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

// handleOperation 处理本地文件操作。mkdir/create/rename/delete 同步执行；
// copy/move 可能耗时或涉及大目录，入队为后台任务并立即返回 202 与 taskID，
// 任务内部通过 progress 回调更新处理进度，错误在返回前映射为公开文案。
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
