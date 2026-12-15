package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gofile/internal/downloadnet"
	"gofile/internal/fsstore"

	"github.com/anacrolix/torrent"
)

var ErrTooLarge = errors.New("下载内容超过大小限制")

type Request struct {
	URL         string                  `json:"url"`
	Destination string                  `json:"destination"`
	Name        string                  `json:"name"`
	Segments    *int                    `json:"segments,omitempty"`
	Network     downloadnet.Selection   `json:"network,omitempty"`
	Connection  *downloadnet.Connection `json:"-"`
}

type Progress func(message string, percent float64)

func Validate(req Request) error {
	if len(req.URL) > 8192 || len(req.Name) > 4096 || len(req.Destination) > 4096 {
		return errors.New("下载链接或保存路径过长")
	}
	if req.Segments != nil && (*req.Segments < 1 || *req.Segments > 8) {
		return errors.New("并行分片数必须在 1–8 之间，自动模式请省略该字段")
	}
	if err := downloadnet.ValidateSelection(req.Network); err != nil {
		return err
	}
	parsed, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil {
		return errors.New("下载链接无效")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Host == "" {
			return errors.New("下载链接缺少服务器地址")
		}
	case "magnet":
		if parsed.Query().Get("xt") == "" {
			return errors.New("Magnet 链接缺少 xt 信息哈希")
		}
	default:
		return errors.New("仅支持 HTTP、HTTPS 或 Magnet 链接")
	}
	if parsed.User != nil {
		return errors.New("下载链接不能包含内嵌账号信息")
	}
	if req.Name != "" {
		if req.Name == "." || req.Name == ".." || strings.ContainsAny(req.Name, "/\\\x00\r\n") {
			return errors.New("保存文件名无效")
		}
	}
	return nil
}

func Download(ctx context.Context, store *fsstore.Store, req Request, maxBytes int64, progress Progress) error {
	return DownloadWithCache(ctx, store, req, maxBytes, "", progress)
}

func DownloadWithCache(ctx context.Context, store *fsstore.Store, req Request, maxBytes int64, cacheDir string, progress Progress) error {
	if maxBytes <= 0 || maxBytes > 1<<62 {
		return errors.New("下载大小限制无效")
	}
	if progress == nil {
		progress = func(string, float64) {}
	}
	if req.Connection.UsesProxy() {
		originalProgress := progress
		progress = func(message string, percent float64) {
			originalProgress(message+" · "+req.Connection.Label, percent)
		}
	}
	if err := Validate(req); err != nil {
		return err
	}
	parsed, _ := url.Parse(strings.TrimSpace(req.URL))
	if strings.EqualFold(parsed.Scheme, "magnet") {
		return downloadMagnet(ctx, store, req, maxBytes, progress)
	}
	return downloadHTTP(ctx, store, req, maxBytes, cacheDir, progress)
}

func downloadHTTPSequential(ctx context.Context, store *fsstore.Store, req Request, maxBytes int64, cacheDir string, progress Progress) error {
	cache, err := newResumeCache(cacheDir, req)
	if err != nil {
		return err
	}
	if cache.Offset > maxBytes {
		return ErrTooLarge
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if err := req.Connection.ConfigureHTTP(transport); err != nil {
		return err
	}
	transport.ResponseHeaderTimeout = 30 * time.Second
	transport.MaxResponseHeaderBytes = 32 << 10
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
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
		},
	}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(req.URL), nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "GoFile/1.0")
	request.Header.Set("Accept-Encoding", "identity")
	if cache.Offset > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", cache.Offset))
		if cache.Meta.ETag != "" {
			request.Header.Set("If-Range", cache.Meta.ETag)
		} else if cache.Meta.LastModified != "" {
			request.Header.Set("If-Range", cache.Meta.LastModified)
		}
	}
	progress("正在连接下载服务器", 0)
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("无法连接下载服务器")
	}
	defer response.Body.Close()
	total := int64(-1)
	switch response.StatusCode {
	case http.StatusOK:
		if cache.Offset > 0 {
			progress("服务器未接受 Range，已从头重新下载", 0)
			if err := cache.reset(); err != nil {
				return err
			}
		}
		total = response.ContentLength
	case http.StatusPartialContent:
		start, end, rangeTotal, err := parseContentRange(response.Header.Get("Content-Range"))
		if err != nil || start != cache.Offset {
			return errors.New("续传响应的 Content-Range 与本地文件不一致")
		}
		if response.ContentLength >= 0 && response.ContentLength != end-start+1 {
			return errors.New("续传响应长度与 Content-Range 不一致")
		}
		total = rangeTotal
	case http.StatusRequestedRangeNotSatisfiable:
		rangeTotal, parseErr := contentRange416(response.Header.Get("Content-Range"))
		if parseErr == nil && cache.Offset > 0 && rangeTotal == cache.Offset {
			cache.Meta.Total = rangeTotal
			if err := cache.save(); err != nil {
				return err
			}
			return commitCache(ctx, store, cache, req, progress)
		}
		if cache.Offset > 0 {
			if err := cache.reset(); err != nil {
				return err
			}
		}
		return errors.New("下载范围已失效，已重置缓存，请重试")
	default:
		return fmt.Errorf("下载服务器返回 HTTP %d", response.StatusCode)
	}
	if total < 0 && response.ContentLength >= 0 {
		total = cache.Offset + response.ContentLength
	}
	if total > maxBytes {
		return ErrTooLarge
	}
	if total >= 0 && cache.Offset > total {
		return errors.New("本地续传文件大于服务器内容")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" && cache.Offset > 0 && cache.Meta.Name != "" {
		name = cache.Meta.Name
	}
	if name == "" {
		name = responseFilename(response)
	}
	if err := Validate(Request{URL: req.URL, Name: name}); err != nil {
		return errors.New("服务器返回的文件名无效")
	}
	validators, err := responseValidators(response, cache.Meta)
	if err != nil {
		if resetErr := cache.reset(); resetErr != nil {
			return resetErr
		}
		return err
	}
	validators.Name = name
	validators.Total = total
	cache.Meta = validators
	if cache.Offset == 0 && response.StatusCode == http.StatusOK && shouldSegment(req, response, total) {
		cache.Meta.Version = 1
		cache.Meta.Mode = "segments"
		_ = response.Body.Close()
		return downloadSegments(ctx, store, req, client, cache, maxBytes, progress)
	}
	file, err := os.OpenFile(cache.file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	limited := &io.LimitedReader{R: response.Body, N: maxBytes - cache.Offset + 1}
	written, copyErr := copyWithProgress(ctx, file, limited, total, func(percent float64) {
		progress("正在下载 "+name, percent)
	})
	closeErr := file.Close()
	cache.Offset += written
	if copyErr != nil {
		_ = cache.save()
		return copyErr
	}
	if closeErr != nil {
		_ = cache.save()
		return closeErr
	}
	if total >= 0 && cache.Offset != total {
		_ = cache.save()
		return errors.New("下载内容不完整，可继续续传")
	}
	if err := cache.save(); err != nil {
		return err
	}
	return commitCache(ctx, store, cache, req, progress)
}

func commitCache(ctx context.Context, store *fsstore.Store, cache *resumeCache, req Request, progress Progress) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.Open(cache.file)
	if err != nil {
		return err
	}
	defer file.Close()
	progress("正在保存到目标位置", 100)
	name := cache.Meta.Name
	if name == "" {
		name = strings.TrimSpace(req.Name)
	}
	if err := store.Write(path.Join(req.Destination, name), file, false); err != nil {
		return err
	}
	cache.cleanup()
	return nil
}

func responseFilename(response *http.Response) string {
	if disposition := response.Header.Get("Content-Disposition"); disposition != "" {
		if _, params, err := mime.ParseMediaType(disposition); err == nil {
			if name := cleanDerivedName(params["filename"]); name != "" {
				return name
			}
		}
	}
	if name := cleanDerivedName(path.Base(response.Request.URL.Path)); name != "" && name != "." && name != "/" {
		return name
	}
	return "download-" + strconv.FormatInt(time.Now().Unix(), 10)
}

func cleanDerivedName(name string) string {
	if decoded, err := url.PathUnescape(name); err == nil {
		name = decoded
	}
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	if name == "." || name == "/" {
		return ""
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name))
}

func copyWithProgress(ctx context.Context, destination io.Writer, source io.Reader, total int64, progress func(float64)) (int64, error) {
	buffer := make([]byte, 64*1024)
	var written int64
	lastUpdate := time.Time{}
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		count, readErr := source.Read(buffer)
		if count > 0 {
			amount, writeErr := destination.Write(buffer[:count])
			written += int64(amount)
			if writeErr != nil {
				return written, writeErr
			}
			if amount != count {
				return written, io.ErrShortWrite
			}
			if total > 0 && time.Since(lastUpdate) >= 250*time.Millisecond {
				progress(float64(written) / float64(total) * 100)
				lastUpdate = time.Now()
			}
		}
		if readErr == io.EOF {
			return written, nil
		}
		if readErr != nil {
			return written, readErr
		}
	}
}

type contextNetworkDialer interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}

type torrentSOCKSDialer struct {
	dialer contextNetworkDialer
}

func (d *torrentSOCKSDialer) DialerNetwork() string { return "tcp" }

func (d *torrentSOCKSDialer) Dial(ctx context.Context, address string) (net.Conn, error) {
	return d.dialer.DialContext(ctx, "tcp", address)
}

func (d *torrentSOCKSDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, errors.New("BT 代理模式仅允许 TCP 连接")
	}
	return d.dialer.DialContext(ctx, network, address)
}

func downloadMagnet(ctx context.Context, store *fsstore.Store, req Request, maxBytes int64, progress Progress) error {
	if req.Connection.UsesProxy() && req.Connection.SOCKSProxy == nil {
		return errors.New("BT 实验代理仅支持 SOCKS5，不会回退到直连")
	}
	return downloadMagnetConfigured(ctx, store, req, maxBytes, progress, nil)
}

func downloadMagnetConfigured(ctx context.Context, store *fsstore.Store, req Request, maxBytes int64, progress Progress, configure func(*torrent.Client, *torrent.Torrent)) error {
	temporary, err := os.MkdirTemp("", ".gofile-bt-download-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	config := torrent.NewDefaultClientConfig()
	config.DataDir = temporary
	config.ListenPort = 0
	config.Seed = false
	config.NoDefaultPortForwarding = true
	config.DisableWebtorrent = true
	config.EstablishedConnsPerTorrent = 8
	config.HalfOpenConnsPerTorrent = 4
	config.TotalHalfOpenConns = 4
	config.TorrentPeersHighWater = 32
	config.TorrentPeersLowWater = 8
	config.MaxPendingIncomingHandshakes = 16
	config.MaxPendingIncomingHandshakesPerIp = 2
	config.MaxAllocPeerRequestDataPerConn = 64 << 10
	config.MaxUnverifiedBytes = 1 << 20
	config.PieceHashersPerTorrent = 1
	if req.Segments != nil {
		connections := *req.Segments
		config.EstablishedConnsPerTorrent = connections
		config.HalfOpenConnsPerTorrent = min(4, connections)
		config.TotalHalfOpenConns = min(4, connections)
		config.TorrentPeersHighWater = max(8, connections*4)
		config.TorrentPeersLowWater = max(1, connections)
	}
	var torrentProxy *torrentSOCKSDialer
	var proxyTransport *http.Transport
	if req.Connection.UsesProxy() {
		dialer, err := req.Connection.SOCKS5Dialer()
		if err != nil {
			return err
		}
		torrentProxy = &torrentSOCKSDialer{dialer: dialer}
		config.DialForPeerConns = false
		config.AcceptPeerConnections = false
		config.DisableUTP = true
		config.NoDHT = true
		config.TrackerListenPacket = func(string, string) (net.PacketConn, error) {
			return nil, errors.New("BT 代理模式禁用 UDP Tracker")
		}
		config.HTTPDialContext = torrentProxy.DialContext
		config.TrackerDialContext = torrentProxy.DialContext
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if err := req.Connection.ConfigureHTTP(transport); err != nil {
			return err
		}
		proxyTransport = transport
		config.WebTransport = transport
	}
	if proxyTransport != nil {
		defer proxyTransport.CloseIdleConnections()
	}
	client, err := torrent.NewClient(config)
	if err != nil {
		return errors.New("无法启动 BitTorrent 下载引擎")
	}
	closed := false
	defer func() {
		if !closed {
			client.Close()
		}
	}()
	if torrentProxy != nil {
		client.AddDialer(torrentProxy)
	}
	item, err := client.AddMagnet(strings.TrimSpace(req.URL))
	if err != nil {
		return errors.New("Magnet 链接无效")
	}
	if req.Segments != nil {
		item.SetMaxEstablishedConns(*req.Segments)
	}
	if configure != nil {
		configure(client, item)
	}
	progress("正在获取 BT 元数据", 0)
	metadataTimer := time.NewTimer(10 * time.Minute)
	defer metadataTimer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-metadataTimer.C:
		return errors.New("获取 BT 元数据超时")
	case <-item.GotInfo():
	}
	if item.Length() < 0 || item.Length() > maxBytes {
		return ErrTooLarge
	}
	if item.Info().PieceLength <= 0 || item.Info().PieceLength > 1<<20 {
		return errors.New("BT piece 长度超过低内存模式限制")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = cleanDerivedName(item.Info().BestName())
	}
	if err := Validate(Request{URL: req.URL, Name: name}); err != nil || name == "" {
		return errors.New("BT 内容名称无效")
	}
	if err := validateTorrentFiles(item, maxBytes); err != nil {
		return err
	}
	downloadMessage := "正在下载 BT 内容 " + name
	if req.Segments != nil {
		downloadMessage = fmt.Sprintf("正在实验分片下载 BT 内容 %s（%d 连接）", name, *req.Segments)
	}
	progress(downloadMessage, 0)
	item.DownloadAll()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-item.Complete().On():
			goto complete
		case <-ticker.C:
			if item.Length() > 0 {
				progress(downloadMessage, float64(item.BytesCompleted())/float64(item.Length())*100)
			}
		}
	}

complete:
	progress("正在保存到目标位置", 100)
	client.Close()
	closed = true
	if err := ctx.Err(); err != nil {
		return err
	}
	source, err := torrentSourcePath(temporary, item)
	if err != nil {
		return err
	}
	return store.ImportPath(ctx, source, path.Join(req.Destination, name))
}

func validateTorrentFiles(item *torrent.Torrent, maxBytes int64) error {
	files := item.Files()
	if len(files) == 0 {
		return errors.New("BT 内容不包含文件")
	}
	if len(files) > 2048 {
		return errors.New("BT 文件数量超过低内存模式限制")
	}
	var total int64
	for _, file := range files {
		normalized := strings.ReplaceAll(file.Path(), "\\", "/")
		if normalized == "" || strings.HasPrefix(normalized, "/") || (len(normalized) > 1 && normalized[1] == ':') {
			return errors.New("BT 内容包含不安全路径")
		}
		for _, part := range strings.Split(normalized, "/") {
			if part == ".." || part == "" {
				return errors.New("BT 内容包含不安全路径")
			}
		}
		if file.Length() < 0 || total > math.MaxInt64-file.Length() {
			return ErrTooLarge
		}
		total += file.Length()
		if total > maxBytes {
			return ErrTooLarge
		}
	}
	return nil
}

func torrentSourcePath(root string, item *torrent.Torrent) (string, error) {
	files := item.Files()
	if len(files) == 0 {
		return "", os.ErrNotExist
	}
	name := item.Info().BestName()
	if len(files) == 1 {
		name = files[0].Path()
	}
	candidate := filepath.Join(root, filepath.FromSlash(name))
	relative, err := filepath.Rel(root, candidate)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("BT 内容路径超出临时目录")
	}
	if _, err := os.Lstat(candidate); err != nil {
		return "", err
	}
	return candidate, nil
}
