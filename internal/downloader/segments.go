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

// downloadHTTP 根据续传缓存中的模式选择下载路径：
// 非分段缓存走单连接下载，分段缓存走多连接分片续传。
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

// newSegmentHTTPClient 构建分片下载使用的 HTTP 客户端，复用与单连接下载
// 相同的代理配置、超时、响应头上限与重定向安全校验，并允许最多 8 个空闲连接/主机。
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

// shouldSegment 判断是否适合启用多连接分片：
// 内容须已知且大于 1 字节；必须有强 ETag 或 Last-Modified 作为一致性校验；
// 自动模式要求服务器声明 Accept-Ranges；最终连接数必须大于 1。
// 弱 ETag 只有在同时提供 Last-Modified 时才可用。
func shouldSegment(req Request, response *http.Response, total int64) bool {
	if total <= 1 || response.Header.Get("ETag") == "" && response.Header.Get("Last-Modified") == "" || strings.HasPrefix(response.Header.Get("ETag"), "W/") && response.Header.Get("Last-Modified") == "" {
		return false
	}
	if req.Segments == nil && !strings.EqualFold(strings.TrimSpace(response.Header.Get("Accept-Ranges")), "bytes") {
		return false
	}
	return segmentCount(req, total) > 1
}

// segmentCount 决定实际连接数：显式指定则使用 1–8 的值；
// 自动模式按文件大小选择 1/2/4/8（2 MiB、16 MiB、64 MiB 为分界）。
// 连接数不会超过文件字节数，最小为 1。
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

// planSegments 把总长度切成按 1 MiB 对齐的区间，目标区间数最多为连接数的 4 倍
// （上限 512 个），用于动态领取与断点记录；每个区间初始 Next=Start。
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

// segmentDownloadState 聚合并保护多个 worker 共享的下载状态：
// 进度累计、定期保存元数据、首个错误与取消函数。advance 在锁内更新分段
// 确认位置，超过 1 秒才落盘，避免频繁写 JSON；fail 用 sync.Once 记录首个错误并取消其他 worker。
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

// advance 记录某个分段已确认写入 amount 字节，更新总进度，
// 按 250ms/1s 节流进度回调与缓存元数据落盘；保存失败会触发全局取消。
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

// fail 记录首个错误并取消其余 worker；后续错误不会覆盖第一个。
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

// downloadSegments 执行多连接分片下载与续传恢复。
//
// 先校验分段元数据连续覆盖总长度、总大小不超限；还没有分段时按总长度规划。
// 缓存文件按总长度 Truncate（稀疏文件）后用 WriteAt 写入各分段，
// worker 从 jobs 通道领取分段；每个分段由 downloadSegmentPart 校验
// Content-Range、内容校验器与响应长度后写入。全部完成后校验已下载总量与
// 每个分段是否到达 End+1；服务器不接受 Range 时重置缓存并回退单连接，
// 内容变化时重置缓存并要求重试，最后提交缓存。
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
