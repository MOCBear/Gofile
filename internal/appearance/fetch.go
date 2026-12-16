package appearance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	fetchTimeout     = 15 * time.Second
	fetchConcurrency = 2
	maxJSONBytes     = 64 << 10
	maxRedirects     = 3
)

var (
	errBlockedAddress  = errors.New("地址位于禁止访问的网络范围")
	errTooManyRedirect = errors.New("重定向次数过多")
	errInvalidRedirect = errors.New("重定向目标无效")
	errNoAddress       = errors.New("地址未解析出可用网络")
)

var forbiddenPrefixes = []netip.Prefix{
	// IPv4：共享地址、文档、基准测试和保留地址。私有、回环、链路本地由
	// IsPrivate/IsLoopback/IsLinkLocalUnicast 检查，这里补充其余非公网范围。
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	// IPv6：站点本地、文档、基准测试、丢弃、NAT64、6to4、Teredo 等特殊范围。
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3ffe::/16"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("fec0::/10"),
}

// Image 是一张取回并通过校验的背景图片。
type Image struct {
	Data        []byte
	ContentType string
}

// Fetcher 从用户配置的 API 获取背景图片。它不转发 GoFile 的凭据，
// 不读取环境代理，并在每次实际建立连接时检查解析地址。
type Fetcher struct {
	timeout  time.Duration
	sem      chan struct{}
	resolver interface {
		LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
	}
	dialer *net.Dialer
	client *http.Client
}

// NewFetcher 创建具备公网校验和资源限制的取图器。
func NewFetcher() *Fetcher {
	fetcher := &Fetcher{
		timeout:  fetchTimeout,
		sem:      make(chan struct{}, fetchConcurrency),
		resolver: net.DefaultResolver,
		dialer:   &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second},
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            fetcher.dialRemote,
		ForceAttemptHTTP2:      true,
		MaxIdleConns:           4,
		MaxIdleConnsPerHost:    2,
		MaxConnsPerHost:        2,
		IdleConnTimeout:        30 * time.Second,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
	fetcher.client = &http.Client{
		Transport:     transport,
		CheckRedirect: safeRedirect,
	}
	return fetcher
}

// newTestFetcher 仅用于包内测试，让测试可以替换传输层并模拟本地远端服务。
func newTestFetcher(client *http.Client, timeout time.Duration) *Fetcher {
	if timeout <= 0 {
		timeout = time.Second
	}
	return &Fetcher{timeout: timeout, sem: make(chan struct{}, fetchConcurrency), client: client}
}

func safeRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return errTooManyRedirect
	}
	if _, err := validateRemoteURL(req.URL.String()); err != nil {
		return errInvalidRedirect
	}
	// 不把上一跳的查询密钥通过 Referer 发给重定向目标，也不转发任何凭据。
	req.Header.Del("Referer")
	req.Header.Del("Authorization")
	req.Header.Del("Cookie")
	return nil
}

// validateRemoteURL 只允许无凭据的 HTTPS 绝对地址。网络地址限制在连接时执行。
func validateRemoteURL(raw string) (*url.URL, error) {
	if len(raw) == 0 || len(raw) > 4096 || strings.ContainsAny(raw, "\r\n\t") {
		return nil, errors.New("地址无效")
	}
	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.Hostname() == "" {
		return nil, errors.New("地址无效")
	}
	if parsed.Opaque != "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, errors.New("地址包含不支持的部分")
	}
	if strings.Contains(parsed.Hostname(), "%") {
		return nil, errors.New("地址包含不支持的接口区域")
	}
	if port := parsed.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return nil, errors.New("端口无效")
		}
	}
	return parsed, nil
}

func (f *Fetcher) dialRemote(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var addresses []net.IPAddr
	if literal := net.ParseIP(strings.Trim(host, "[]")); literal != nil {
		addresses = []net.IPAddr{{IP: literal}}
	} else {
		addresses, err = f.resolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
	}
	if len(addresses) == 0 {
		return nil, errNoAddress
	}
	// 所有解析结果都必须位于公网，防止混合解析将连接导向本机或局域网。
	for _, item := range addresses {
		if item.Zone != "" || !publicIP(item.IP) {
			return nil, errBlockedAddress
		}
	}
	var lastErr error
	for _, item := range addresses {
		conn, err := f.dialer.DialContext(ctx, network, net.JoinHostPort(item.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errNoAddress
	}
	return nil, lastErr
}

func publicIP(ip net.IP) bool {
	address, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	address = address.Unmap()
	if !address.IsValid() || address.IsUnspecified() || address.IsLoopback() ||
		address.IsPrivate() || address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() ||
		address.IsMulticast() || !address.IsGlobalUnicast() {
		return false
	}
	for _, prefix := range forbiddenPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

// Fetch 从 API 获取一张背景图片。调用方负责依据当前状态提供 API 地址。
func (f *Fetcher) Fetch(parent context.Context, apiURL string) (Image, error) {
	if _, err := validateRemoteURL(apiURL); err != nil {
		return Image{}, badRequest("API 地址必须是有效的 HTTPS 地址")
	}
	ctx, cancel := context.WithTimeout(parent, f.timeout)
	defer cancel()
	select {
	case f.sem <- struct{}{}:
		defer func() { <-f.sem }()
	case <-ctx.Done():
		return Image{}, contextFetchError(ctx)
	}
	image, err := f.fetchImageURL(ctx, apiURL, true)
	if err != nil {
		return Image{}, err
	}
	return image, nil
}

func contextFetchError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return clientError(http.StatusGatewayTimeout, "获取背景图片超时")
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return clientError(http.StatusBadGateway, "无法从 API 获取背景图片")
}

func (f *Fetcher) fetchImageURL(ctx context.Context, rawURL string, allowJSON bool) (Image, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Image{}, clientError(http.StatusBadGateway, "API 请求无效")
	}
	req.Header.Set("Accept", "image/png,image/jpeg,image/webp,application/json")
	req.Header.Set("User-Agent", "GoFile")
	req.Header.Set("Cache-Control", "no-cache")
	response, err := f.client.Do(req)
	if err != nil {
		return Image{}, classifyFetchError(ctx, err)
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Image{}, clientError(http.StatusBadGateway, "背景图片 API 返回了错误状态")
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil {
		return Image{}, clientError(http.StatusBadGateway, "背景图片 API 返回的内容类型无效")
	}
	mediaType = strings.ToLower(mediaType)
	if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") {
		if !allowJSON {
			return Image{}, clientError(http.StatusBadGateway, "背景图片 API 返回了嵌套的 JSON 地址")
		}
		data, err := readLimited(response.Body, maxJSONBytes)
		if err != nil {
			if errors.Is(err, errBodyTooLarge) {
				return Image{}, clientError(http.StatusBadGateway, "背景图片 API 返回的数据过大")
			}
			return Image{}, classifyFetchError(ctx, err)
		}
		var payload struct {
			URL string `json:"url"`
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		if err := decoder.Decode(&payload); err != nil {
			return Image{}, clientError(http.StatusBadGateway, "背景图片 API 返回的 JSON 无效")
		}
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			return Image{}, clientError(http.StatusBadGateway, "背景图片 API 返回的 JSON 无效")
		}
		imageURL := strings.TrimSpace(payload.URL)
		if _, err := validateRemoteURL(imageURL); err != nil {
			return Image{}, clientError(http.StatusBadGateway, "背景图片 API 返回的图片地址无效")
		}
		return f.fetchImageURL(ctx, imageURL, false)
	}
	if !strings.HasPrefix(mediaType, "image/") {
		return Image{}, clientError(http.StatusBadGateway, "背景图片 API 返回的内容不是支持的图片")
	}
	if response.ContentLength > int64(MaxBackgroundBytes) {
		return Image{}, clientError(http.StatusBadGateway, "API 返回的图片超过大小限制")
	}
	data, err := readLimited(response.Body, MaxBackgroundBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			return Image{}, clientError(http.StatusBadGateway, "API 返回的图片超过大小限制")
		}
		return Image{}, classifyFetchError(ctx, err)
	}
	contentType, err := ValidateBackgroundImage(data)
	if err != nil {
		var public *ClientError
		if errors.As(err, &public) {
			return Image{}, clientError(http.StatusBadGateway, "API 返回的图片不可用："+public.Message)
		}
		return Image{}, clientError(http.StatusBadGateway, "API 返回的图片不可用")
	}
	return Image{Data: data, ContentType: contentType}, nil
}

var errBodyTooLarge = errors.New("响应体超过限制")

func readLimited(reader io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errBodyTooLarge
	}
	return data, nil
}

func classifyFetchError(ctx context.Context, err error) error {
	if errors.Is(err, errBlockedAddress) {
		return clientError(http.StatusBadGateway, "API 地址不允许访问")
	}
	if errors.Is(err, errTooManyRedirect) || errors.Is(err, errInvalidRedirect) {
		return clientError(http.StatusBadGateway, "背景图片 API 重定向无效或次数过多")
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return clientError(http.StatusGatewayTimeout, "获取背景图片超时")
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return clientError(http.StatusGatewayTimeout, "获取背景图片超时")
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return context.Canceled
	}
	return clientError(http.StatusBadGateway, "无法从 API 获取背景图片")
}
