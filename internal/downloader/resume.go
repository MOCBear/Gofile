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

func defaultDownloadCache() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "GoFile", "downloads")
}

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

func (c *resumeCache) cleanup() {
	_ = os.Remove(c.file)
	_ = os.Remove(c.metadata)
}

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

func contentRange416(value string) (int64, error) {
	if !strings.HasPrefix(strings.TrimSpace(value), "bytes */") {
		return 0, fmt.Errorf("Content-Range 格式无效")
	}
	return strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(value), "bytes */"), 10, 64)
}
