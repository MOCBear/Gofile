package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gofile/internal/fsstore"
)

var (
	errRangeIgnored  = errors.New("服务器未接受分片 Range")
	errContentChange = errors.New("服务器内容或范围已变化")
)

func downloadHTTP(ctx context.Context, store *fsstore.Store, req Request, maxBytes int64, cacheDir string, progress Progress) error {
	cache, err := newResumeCache(cacheDir, req)
	if err != nil {
		return err
	}
	if cache.Meta.Mode != "segments" {
		return downloadHTTPSequential(ctx, store, req, maxBytes, cacheDir, progress)
	}
	client, err := newSegmentHTTPClient(req)
	if err != nil {
		return err
	}
	defer client.Transport.(*http.Transport).CloseIdleConnections()
	return downloadSegments(ctx, store, req, client, cache, maxBytes, progress)
}

func newSegmentHTTPClient(req Request) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if err := req.Connection.ConfigureHTTP(transport); err != nil {
		return nil, err
	}
	transport.ResponseHeaderTimeout = 30 * time.Second
	transport.MaxResponseHeaderBytes = 32 << 10
	transport.MaxIdleConnsPerHost = 8
	return &http.Client{Transport: transport, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("下载链接重定向次数过多")
		}
		if request.URL.Scheme != "http" && request.URL.Scheme != "https" {
			return errors.New("下载重定向协议不受支持")
		}
		if request.URL.Host == "" || request.URL.User != nil {
			return errors.New("下载重定向地址无效")
		}
		return nil
	}}, nil
}

func shouldSegment(req Request, response *http.Response, total int64) bool {
	if total <= 1 || response.Header.Get("ETag") == "" && response.Header.Get("Last-Modified") == "" || strings.HasPrefix(response.Header.Get("ETag"), "W/") && response.Header.Get("Last-Modified") == "" {
		return false
	}
	if req.Segments == nil && !strings.EqualFold(strings.TrimSpace(response.Header.Get("Accept-Ranges")), "bytes") {
		return false
	}
	return segmentCount(req, total) > 1
}

func segmentCount(req Request, total int64) int {
	count := 0
	if req.Segments != nil {
		count = *req.Segments
	} else {
		switch {
		case total < 2<<20:
			count = 1
		case total < 16<<20:
			count = 2
		case total < 64<<20:
			count = 4
		default:
			count = 8
		}
	}
	if int64(count) > total {
		count = int(total)
	}
	if count < 1 {
		count = 1
	}
	return count
}

func planSegments(total int64, connections int) []segmentMetadata {
	target := connections * 4
	if target > 512 {
		target = 512
	}
	chunk := (total + int64(target) - 1) / int64(target)
	if chunk < 1<<20 {
		chunk = 1 << 20
	}
	segments := make([]segmentMetadata, 0, target)
	for start := int64(0); start < total; {
		end := start + chunk - 1
		if end >= total || end < start {
			end = total - 1
		}
		segments = append(segments, segmentMetadata{Start: start, End: end, Next: start})
		start = end + 1
	}
	return segments
}

type segmentDownloadState struct {
	mu         sync.Mutex
	cache      *resumeCache
	downloaded int64
	progress   Progress
	name       string
	workers    int
	lastUpdate time.Time
	lastSave   time.Time
	cancel     context.CancelFunc
	err        error
	errOnce    sync.Once
}

func (s *segmentDownloadState) advance(index int, amount int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	segment := &s.cache.Meta.Segments[index]
	segment.Next += int64(amount)
	s.downloaded += int64(amount)
	now := time.Now()
	if now.Sub(s.lastUpdate) >= 250*time.Millisecond {
		s.progress(fmt.Sprintf("正在分片下载 %s（%d 连接）", s.name, s.workers), float64(s.downloaded)/float64(s.cache.Meta.Total)*100)
		s.lastUpdate = now
	}
	if now.Sub(s.lastSave) >= time.Second {
		if err := s.cache.save(); err != nil {
			s.fail(err)
			return err
		}
		s.lastSave = now
	}
	return nil
}

func (s *segmentDownloadState) fail(err error) {
	s.errOnce.Do(func() {
		s.err = err
		s.cancel()
	})
}

func (s *segmentDownloadState) firstError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func downloadSegments(ctx context.Context, store *fsstore.Store, req Request, client *http.Client, cache *resumeCache, maxBytes int64, progress Progress) error {
	if err := validateSegmentsReady(cache.Meta); err != nil {
		return err
	}
	if cache.Meta.Total > maxBytes {
		return ErrTooLarge
	}
	connections := segmentCount(req, cache.Meta.Total)
	if len(cache.Meta.Segments) == 0 {
		cache.Meta.Segments = planSegments(cache.Meta.Total, connections)
	}
	file, err := os.OpenFile(cache.file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
	}()
	if err := file.Truncate(cache.Meta.Total); err != nil {
		return err
	}
	if err := cache.save(); err != nil {
		return err
	}
	workerContext, cancel := context.WithCancel(ctx)
	defer cancel()
	state := &segmentDownloadState{cache: cache, progress: progress, name: cache.Meta.Name, workers: connections, lastSave: time.Now(), cancel: cancel}
	jobs := make(chan int, len(cache.Meta.Segments))
	for index, segment := range cache.Meta.Segments {
		state.downloaded += segment.Next - segment.Start
		if segment.Next <= segment.End {
			jobs <- index
		}
	}
	close(jobs)
	progress(fmt.Sprintf("正在分片下载 %s（%d 连接）", cache.Meta.Name, connections), float64(state.downloaded)/float64(cache.Meta.Total)*100)
	var workers sync.WaitGroup
	for range connections {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				if workerContext.Err() != nil {
					return
				}
				if err := downloadSegmentPart(workerContext, client, req.URL, cache.Meta, index, file, state); err != nil {
					state.fail(err)
					return
				}
			}
		}()
	}
	workers.Wait()
	firstError := state.firstError()
	if firstError == nil {
		if err := file.Sync(); err != nil {
			firstError = err
		}
	}
	closeErr := file.Close()
	closed = true
	if firstError == nil && closeErr != nil {
		firstError = closeErr
	}
	if err := cache.save(); err != nil && firstError == nil {
		firstError = err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(firstError, errRangeIgnored) {
		if err := cache.reset(); err != nil {
			return err
		}
		one := 1
		req.Segments = &one
		progress("服务器未接受分片，已改用单连接下载", 0)
		return downloadHTTPSequential(ctx, store, req, maxBytes, filepath.Dir(cache.file), progress)
	}
	if errors.Is(firstError, errContentChange) {
		if err := cache.reset(); err != nil {
			return err
		}
		return errors.New("下载内容或范围已变化，缓存已安全重置，请重试")
	}
	if firstError != nil {
		return firstError
	}
	if state.downloaded != cache.Meta.Total {
		return errors.New("分片下载内容不完整，可继续续传")
	}
	for _, segment := range cache.Meta.Segments {
		if segment.Next != segment.End+1 {
			return errors.New("分片下载区间不完整，可继续续传")
		}
	}
	return commitCache(ctx, store, cache, req, progress)
}

func validateSegmentsReady(metadata resumeMetadata) error {
	if len(metadata.Segments) == 0 {
		if metadata.Version != 1 || metadata.Mode != "segments" || metadata.Total <= 0 || metadata.ETag == "" && metadata.LastModified == "" {
			return errors.New("分片续传元数据无效")
		}
		return nil
	}
	return validateSegments(metadata)
}

func downloadSegmentPart(ctx context.Context, client *http.Client, address string, metadata resumeMetadata, index int, file *os.File, state *segmentDownloadState) error {
	segment := metadata.Segments[index]
	position := segment.Next
	if position > segment.End {
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(address), nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "GoFile/1.0")
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", position, segment.End))
	if metadata.ETag != "" {
		request.Header.Set("If-Range", metadata.ETag)
	} else if metadata.LastModified != "" {
		request.Header.Set("If-Range", metadata.LastModified)
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("分片连接下载服务器失败")
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
		return errRangeIgnored
	case http.StatusRequestedRangeNotSatisfiable, http.StatusPreconditionFailed:
		return errContentChange
	case http.StatusPartialContent:
	default:
		return fmt.Errorf("分片服务器返回 HTTP %d", response.StatusCode)
	}
	start, end, total, err := parseContentRange(response.Header.Get("Content-Range"))
	if err != nil || start != position || end != segment.End || total != metadata.Total {
		return fmt.Errorf("%w: Content-Range 与请求不一致", errContentChange)
	}
	expected := end - start + 1
	if response.ContentLength >= 0 && response.ContentLength != expected {
		return errors.New("分片响应长度与 Content-Range 不一致")
	}
	validators, err := responseValidators(response, metadata)
	if err != nil || validators.ETag != metadata.ETag || validators.LastModified != metadata.LastModified {
		return errContentChange
	}
	buffer := make([]byte, 64<<10)
	remaining := expected
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		readBuffer := buffer
		if remaining < int64(len(readBuffer)) {
			readBuffer = readBuffer[:remaining]
		}
		count, readErr := response.Body.Read(readBuffer)
		if count > 0 {
			written, writeErr := file.WriteAt(buffer[:count], position)
			if written > 0 {
				position += int64(written)
				remaining -= int64(written)
				if err := state.advance(index, written); err != nil {
					return err
				}
			}
			if writeErr != nil {
				return writeErr
			}
			if written != count {
				return io.ErrShortWrite
			}
		}
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		if remaining == 0 {
			break
		}
		if readErr == io.EOF {
			return errors.New("分片响应不完整，可继续续传")
		}
	}
	var extra [1]byte
	count, readErr := response.Body.Read(extra[:])
	if count > 0 {
		return fmt.Errorf("%w: 分片响应包含额外数据", errContentChange)
	}
	if readErr != nil && readErr != io.EOF {
		return readErr
	}
	return nil
}
