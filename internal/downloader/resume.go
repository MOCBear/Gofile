package downloader

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type segmentMetadata struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Next  int64 `json:"next"`
}

type resumeMetadata struct {
	Version      int               `json:"version,omitempty"`
	Mode         string            `json:"mode,omitempty"`
	Name         string            `json:"name"`
	ETag         string            `json:"etag,omitempty"`
	LastModified string            `json:"lastModified,omitempty"`
	Total        int64             `json:"total"`
	Segments     []segmentMetadata `json:"segments,omitempty"`
}

type resumeCache struct {
	file     string
	metadata string
	Offset   int64
	Meta     resumeMetadata
}

// defaultDownloadCache 返回默认续传缓存目录：用户缓存目录下的 GoFile/downloads，
// 取不到用户缓存目录时退回系统临时目录。
func defaultDownloadCache() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "GoFile", "downloads")
}

// newResumeCache 打开或初始化某个下载请求对应的缓存文件与元数据。
//
// 缓存隔离键由“链接 + 保存目录 + 文件名 + 代理指纹”计算 SHA256，
// 因此同一链接经不同代理或保存到不同位置不会复用数据。函数会校验
// .part 是普通文件、元数据 JSON 可解析、分段元数据合法；若 .part 存在但
// 元数据缺失、分段总长度与文件实际长度不一致或元数据损坏，会重置
// （清空数据与元数据）后返回干净缓存，避免混用不同版本内容。
// 分段模式的 Offset 设为 0，由分段元数据记录每段进度。
func newResumeCache(directory string, req Request) (*resumeCache, error) {
	if directory == "" {
		directory = defaultDownloadCache()
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	identity := strings.TrimSpace(req.URL) + "\n" + req.Destination + "\n" + req.Name
	if req.Connection != nil && req.Connection.Fingerprint != "" {
		identity += "\n" + req.Connection.Fingerprint
	}
	hash := sha256.Sum256([]byte(identity))
	name := hex.EncodeToString(hash[:])
	cache := &resumeCache{file: filepath.Join(directory, name+".part"), metadata: filepath.Join(directory, name+".json")}
	info, statErr := os.Stat(cache.file)
	if statErr == nil {
		if !info.Mode().IsRegular() {
			return nil, errors.New("续传缓存不是普通文件")
		}
		cache.Offset = info.Size()
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	data, readErr := os.ReadFile(cache.metadata)
	if readErr == nil {
		if err := json.Unmarshal(data, &cache.Meta); err != nil {
			return nil, errors.New("续传元数据无效")
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, readErr
	} else if cache.Offset > 0 {
		if err := cache.reset(); err != nil {
			return nil, err
		}
		return cache, nil
	}
	if cache.Meta.Mode == "segments" {
		if err := validateSegments(cache.Meta); err != nil {
			return nil, err
		}
		if statErr != nil || info.Size() != cache.Meta.Total {
			if err := cache.reset(); err != nil {
				return nil, err
			}
			return cache, nil
		}
		cache.Offset = 0
	} else if cache.Meta.Mode != "" {
		return nil, errors.New("续传缓存模式无效")
	}
	return cache, nil
}

// save 通过同目录临时文件 + fsync + rename 原子写入续传元数据（0600）。
// 元数据只含校验器、名称、长度与分段进度，不含链接中的原始凭据。
func (c *resumeCache) save() error {
	data, err := json.Marshal(c.Meta)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(c.metadata), ".resume-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(name, c.metadata)
}

// reset 清空 .part 内容并删除续传元数据，同时复位内存中的 Offset/Meta。
// 用于服务器校验器变化、Range 不被接受或元数据非法后的安全重启。
func (c *resumeCache) reset() error {
	file, err := os.OpenFile(c.file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Remove(c.metadata); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	c.Offset = 0
	c.Meta = resumeMetadata{}
	return nil
}

// cleanup 在内容成功导入目标位置后删除缓存数据与元数据。
func (c *resumeCache) cleanup() {
	_ = os.Remove(c.file)
	_ = os.Remove(c.metadata)
}

// validateSegments 校验分段元数据必须连续、无重叠地覆盖 [0,Total)：
// Version 必须为 1，分段数 1–512，每个分段的 Next 位于 [Start, End+1]。
// 任何非法值都返回错误，调用方据此重置缓存。
func validateSegments(metadata resumeMetadata) error {
	if metadata.Version != 1 || metadata.Total <= 0 || len(metadata.Segments) == 0 || len(metadata.Segments) > 512 {
		return errors.New("分片续传元数据无效")
	}
	position := int64(0)
	for _, segment := range metadata.Segments {
		if segment.Start != position || segment.End < segment.Start || segment.End >= metadata.Total || segment.Next < segment.Start || segment.Next > segment.End+1 {
			return errors.New("分片续传区间无效")
		}
		position = segment.End + 1
	}
	if position != metadata.Total {
		return errors.New("分片续传总长度无效")
	}
	return nil
}

// parseContentRange 解析 "bytes start-end/total" 形式的 Content-Range，
// total 为 "*" 时返回 -1。检查 start/end/total 的边界，非法格式返回错误。
func parseContentRange(value string) (start, end, total int64, err error) {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "bytes ") {
		return 0, 0, 0, errors.New("Content-Range 格式无效")
	}
	parts := strings.Split(strings.TrimPrefix(value, "bytes "), "/")
	if len(parts) != 2 {
		return 0, 0, 0, errors.New("Content-Range 格式无效")
	}
	rangeParts := strings.Split(parts[0], "-")
	if len(rangeParts) != 2 {
		return 0, 0, 0, errors.New("Content-Range 格式无效")
	}
	start, err = strconv.ParseInt(rangeParts[0], 10, 64)
	if err != nil {
		return 0, 0, 0, err
	}
	end, err = strconv.ParseInt(rangeParts[1], 10, 64)
	if err != nil {
		return 0, 0, 0, err
	}
	total = -1
	if parts[1] != "*" {
		total, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return 0, 0, 0, err
		}
	}
	if start < 0 || end < start || (total >= 0 && end >= total) {
		return 0, 0, 0, errors.New("Content-Range 范围无效")
	}
	return start, end, total, nil
}

// responseValidators 合并响应中的 ETag 与 Last-Modified 到续传元数据。
// 如果之前已有校验器且本次响应与之不同，返回错误要求调用方重置缓存，
// 防止把不同版本的文件拼接在一起；弱 ETag 不作为强校验器保存。
func responseValidators(response *http.Response, current resumeMetadata) (resumeMetadata, error) {
	metadata := current
	if etag := response.Header.Get("ETag"); etag != "" {
		if current.ETag != "" && current.ETag != etag {
			return metadata, errors.New("下载内容 ETag 已变化，请重置续传")
		}
		if !strings.HasPrefix(etag, "W/") {
			metadata.ETag = etag
		}
	}
	if modified := response.Header.Get("Last-Modified"); modified != "" {
		if current.LastModified != "" && current.LastModified != modified {
			return metadata, errors.New("下载内容 Last-Modified 已变化，请重置续传")
		}
		metadata.LastModified = modified
	}
	return metadata, nil
}

// contentRange416 解析 416 响应的 "bytes */total"，返回远端总长度。
func contentRange416(value string) (int64, error) {
	if !strings.HasPrefix(strings.TrimSpace(value), "bytes */") {
		return 0, fmt.Errorf("Content-Range 格式无效")
	}
	return strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(value), "bytes */"), 10, 64)
}
