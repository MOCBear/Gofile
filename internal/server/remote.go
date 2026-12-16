package server

import (
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"gofile/internal/remote"
)

// handleRemotes 列出已连接与已保存的远程位置，或连接新的远程位置。
// 连接成功后会把密码/私钥交给 saveRemoteProfile 迁移到钥匙串。
func (s *Server) handleRemotes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.remoteInfos())
	case http.MethodPost:
		var config remote.Config
		if !decodeJSON(w, r, &config) {
			return
		}
		info, err := s.remotes.Connect(r.Context(), config)
		if err != nil {
			writeError(w, err, http.StatusBadRequest)
			return
		}
		info = s.saveRemoteProfile(info, config)
		writeJSON(w, http.StatusCreated, info)
	default:
		methodNotAllowed(w)
	}
}

// handleRemoteDelete 断开并移除一个已连接的远程位置。
func (s *Server) handleRemoteDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.remotes.Disconnect(r.PathValue("id")); err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRemoteList 列出指定远程连接的目录内容。
func (s *Server) handleRemoteList(w http.ResponseWriter, r *http.Request) {
	connection, err := s.remotes.Get(r.URL.Query().Get("id"))
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	entries, err := connection.List(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "path": r.URL.Query().Get("path")})
}

// handleRemoteFile 处理远程文件的 GET 读取（流式响应）/PUT 上传/DELETE。
// 读取路径统一由 remote.Connection 解析到配置的远程根目录内。
func (s *Server) handleRemoteFile(w http.ResponseWriter, r *http.Request) {
	connection, err := s.remotes.Get(r.URL.Query().Get("id"))
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	rel := r.URL.Query().Get("path")
	switch r.Method {
	case http.MethodGet:
		reader, err := connection.Open(rel)
		if err != nil {
			writeError(w, err, http.StatusBadRequest)
			return
		}
		defer reader.Close()
		name := path.Base(rel)
		w.Header().Set("Content-Type", mimeByName(name))
		disposition := "inline"
		if r.URL.Query().Get("download") == "1" {
			disposition = "attachment"
		}
		w.Header().Set("Content-Disposition", contentDisposition(disposition, name))
		if _, err := io.Copy(w, reader); err != nil {
			return
		}
	case http.MethodPut:
		body := http.MaxBytesReader(w, r.Body, s.maxUploadBytes)
		if err := connection.Write(rel, body); err != nil {
			writeError(w, err, http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		if err := connection.Delete(rel, r.URL.Query().Get("directory") == "true"); err != nil {
			writeError(w, err, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		methodNotAllowed(w)
	}
}

// handleRemoteOperation 处理远程目录的重命名、删除、创建目录等操作。
func (s *Server) handleRemoteOperation(w http.ResponseWriter, r *http.Request) {
	var req operationRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	connection, err := s.remotes.Get(r.URL.Query().Get("id"))
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	switch req.Action {
	case "mkdir":
		err = connection.Mkdir(req.Path)
	case "create":
		err = connection.Write(req.Path, strings.NewReader(""))
	case "rename":
		err = connection.Rename(req.From, req.To)
	case "delete":
		for _, rel := range req.Paths {
			if err = connection.Delete(rel, false); err != nil {
				break
			}
		}
	default:
		err = fmt.Errorf("远程位置不支持该操作")
	}
	if err != nil {
		writeError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func mimeByName(name string) string {
	ext := strings.ToLower(path.Ext(name))
	values := map[string]string{".txt": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8", ".json": "text/plain; charset=utf-8", ".html": "text/plain; charset=utf-8", ".svg": "text/plain; charset=utf-8", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp", ".mp3": "audio/mpeg", ".wav": "audio/wav", ".ogg": "audio/ogg", ".mp4": "video/mp4", ".webm": "video/webm", ".pdf": "application/pdf"}
	if value := values[ext]; value != "" {
		return value
	}
	return "application/octet-stream"
}
