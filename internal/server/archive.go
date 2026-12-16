package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"gofile/internal/fsstore"
	"log/slog"
)

type archiveRequest struct {
	Paths       []string `json:"paths"`
	Path        string   `json:"path"`
	Destination string   `json:"destination"`
	Format      string   `json:"format"`
	Entries     []string `json:"entries"`
}

// handleCompress 校验格式与输入后创建压缩任务。目标已存在时直接返回 409，
// 任务成功后通过 store.Write 以非覆盖方式提交，避免并发创建同名归档。
func (s *Server) handleCompress(w http.ResponseWriter, r *http.Request) {
	var req archiveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Format != "zip" && req.Format != "7z" && req.Format != "tar" {
		writeError(w, fmt.Errorf("压缩格式仅支持 ZIP、7z、TAR；RAR 仅支持解压"), http.StatusBadRequest)
		return
	}
	if len(req.Paths) == 0 {
		writeError(w, fmt.Errorf("未选择要压缩的文件"), http.StatusBadRequest)
		return
	}
	output, err := s.store.Resolve(req.Destination, false)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	if _, err := os.Lstat(output); err == nil {
		writeError(w, fsstore.ErrConflict, http.StatusConflict)
		return
	}
	task, taskErr := s.tasks.Enqueue("compress", "排队等待压缩", func(ctx context.Context, taskID string) error {
		err := s.compressTask(ctx, req, func(value float64) {
			s.tasks.Update(taskID, "正在使用 7-Zip 压缩", value)
		})
		if err != nil {
			slog.Error("archive task failed", "taskID", taskID, "error", err)
		}
		return publicTaskError(err)
	})
	if taskErr != nil {
		writeError(w, taskErr, http.StatusTooManyRequests)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"taskID": task.ID})
}

// compressTask 把输入复制到快照，调用 7zz 写入临时归档，再导入目标位置。
// 快照和临时归档都在 defer 中清理。
func (s *Server) compressTask(ctx context.Context, req archiveRequest, progress func(float64)) error {
	snapshot, inputs, cleanup, err := s.store.Snapshot(ctx, req.Paths)
	if err != nil {
		return err
	}
	defer cleanup()
	file, err := os.CreateTemp("", ".gofile-compress-*")
	if err != nil {
		return err
	}
	output := file.Name()
	if err := file.Close(); err != nil {
		os.Remove(output)
		return err
	}
	if err := os.Remove(output); err != nil {
		return err
	}
	defer os.Remove(output)
	if err := s.archive.Create(ctx, snapshot, output, inputs, req.Format, progress); err != nil {
		return err
	}
	file, err = os.Open(output)
	if err != nil {
		return err
	}
	defer file.Close()
	return s.store.Write(req.Destination, file, false)
}

// handleExtract 校验归档文件（非目录）与目标不存在后创建解压任务。
func (s *Server) handleExtract(w http.ResponseWriter, r *http.Request) {
	var req archiveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	entry, err := s.store.Stat(req.Path)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	if entry.Directory {
		writeError(w, fmt.Errorf("归档路径不能是目录"), http.StatusBadRequest)
		return
	}
	destination, err := s.store.Resolve(req.Destination, false)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	if _, err := os.Lstat(destination); err == nil {
		writeError(w, fsstore.ErrConflict, http.StatusConflict)
		return
	}
	task, taskErr := s.tasks.Enqueue("extract", "排队等待解压", func(ctx context.Context, taskID string) error {
		err := s.extractTask(ctx, req, func(value float64) {
			s.tasks.Update(taskID, "正在使用 7-Zip 解压", value)
		})
		if err != nil {
			slog.Error("archive task failed", "taskID", taskID, "error", err)
		}
		return publicTaskError(err)
	})
	if taskErr != nil {
		writeError(w, taskErr, http.StatusTooManyRequests)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"taskID": task.ID})
}

// extractTask 对归档做快照，解压到临时目录，再把结果作为新目录导入目标。
// 目标在任务开始前由 handleExtract 检查不存在，导入阶段会再次检查。
func (s *Server) extractTask(ctx context.Context, req archiveRequest, progress func(float64)) error {
	snapshot, inputs, cleanup, err := s.store.Snapshot(ctx, []string{req.Path})
	if err != nil {
		return err
	}
	defer cleanup()
	temp, err := os.MkdirTemp("", ".gofile-extract-task-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	output := filepath.Join(temp, "output")
	if err := s.archive.ExtractEntries(ctx, filepath.Join(snapshot, inputs[0]), output, req.Entries, progress); err != nil {
		return err
	}
	return s.store.ImportDirectory(ctx, output, req.Destination)
}

// handleISOList 只读列出 ISO/归档内容。先校验路径是普通文件再创建快照，
// 避免对目录（尤其是根目录）递归快照造成磁盘与 CPU 滥用。
func (s *Server) handleISOList(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	info, err := s.store.Stat(rel)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	// 快照会递归复制目标路径；提前拒绝目录，避免请求根目录时复制整个管理目录。
	if info.Directory {
		writeError(w, fmt.Errorf("归档路径不能是目录"), http.StatusBadRequest)
		return
	}
	snapshot, inputs, cleanup, err := s.store.Snapshot(r.Context(), []string{rel})
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	defer cleanup()
	entries, err := s.archive.List(r.Context(), filepath.Join(snapshot, inputs[0]))
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

// handleISOFile 预览归档内单个条目：限制 32 MiB，使用受限 CSP 与 sandbox，
// 仅对白名单媒体类型内联显示，其他类型强制作为附件下载。
func (s *Server) handleISOFile(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("path")
	info, err := s.store.Stat(rel)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	if info.Directory {
		writeError(w, fmt.Errorf("归档路径不能是目录"), http.StatusBadRequest)
		return
	}
	snapshot, inputs, cleanup, err := s.store.Snapshot(r.Context(), []string{rel})
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	defer cleanup()
	file, size, cleanupEntry, err := s.archive.OpenEntry(r.Context(), filepath.Join(snapshot, inputs[0]), r.URL.Query().Get("entry"), 32<<20)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	defer cleanupEntry()
	name := path.Base(r.URL.Query().Get("entry"))
	contentType, disposition := archiveContentType(name)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; media-src data:; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("Content-Disposition", contentDisposition(disposition, name))
	_, _ = io.CopyN(w, file, size)
}

func archiveContentType(name string) (string, string) {
	ext := strings.ToLower(path.Ext(name))
	textTypes := map[string]string{".txt": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8", ".log": "text/plain; charset=utf-8", ".json": "text/plain; charset=utf-8", ".js": "text/plain; charset=utf-8", ".css": "text/plain; charset=utf-8", ".html": "text/plain; charset=utf-8", ".htm": "text/plain; charset=utf-8", ".svg": "text/plain; charset=utf-8", ".xml": "text/plain; charset=utf-8", ".csv": "text/plain; charset=utf-8"}
	if value := textTypes[ext]; value != "" {
		return value, "inline"
	}
	safeTypes := map[string]string{".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp", ".mp3": "audio/mpeg", ".wav": "audio/wav", ".ogg": "audio/ogg", ".mp4": "video/mp4", ".webm": "video/webm", ".pdf": "application/pdf"}
	if value := safeTypes[ext]; value != "" {
		return value, "inline"
	}
	return "application/octet-stream", "attachment"
}

// handleDownload 把选中的本地文件/目录先快照，再用 7zz 打包成 zip，
// 最后以附件形式返回“GoFile-下载.zip”。快照与临时 zip 都在请求结束后清理。
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	var req archiveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Paths) == 0 {
		writeError(w, fmt.Errorf("未选择要下载的文件"), http.StatusBadRequest)
		return
	}
	snapshot, inputs, cleanup, err := s.store.Snapshot(r.Context(), req.Paths)
	if err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	defer cleanup()
	temp, err := os.MkdirTemp("", ".gofile-download-*")
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(temp)
	output := filepath.Join(temp, "GoFile-下载.zip")
	if err := s.archive.Create(r.Context(), snapshot, output, inputs, "zip", nil); err != nil {
		writeError(w, err, errorStatus(err))
		return
	}
	file, err := os.Open(output)
	if err != nil {
		writeError(w, err, http.StatusInternalServerError)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", contentDisposition("attachment", "GoFile-下载.zip"))
	http.ServeFile(w, r, output)
}
