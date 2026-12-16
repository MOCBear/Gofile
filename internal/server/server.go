package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"gofile/internal/appearance"
	"gofile/internal/archive"
	"gofile/internal/downloadnet"
	"gofile/internal/fsstore"
	"gofile/internal/mysqlstore"
	"gofile/internal/profiles"
	"gofile/internal/proxycore"
	"gofile/internal/remote"
	"gofile/internal/secrets"
	"gofile/internal/settings"
	"gofile/internal/tasks"
)

const requestHeader = "X-GoFile-Request"

// Options 是 NewWithOptions 的启动配置；零值字段会回退到安全默认值，
// 但监听非回环地址时的访问令牌由 main 强制要求。
type Options struct {
	Token            string
	AllowedHosts     []string
	MaxUploadBytes   int64
	MaxDownloadBytes int64
	DownloadCacheDir string
	SettingsPath     string
	AppearanceDir    string
	ProxyCoreDir     string
}

// Server 聚合所有子系统的 HTTP 门面。mux 负责路由分发；
// mysqlOps 是限制并发 MySQL 请求的容量为 2 的信号量；
// 其余字段在启动时初始化后只读（偏好设置通过 settings.Manager 并发读取）。
type Server struct {
	store             *fsstore.Store
	archive           *archive.SevenZip
	remotes           *remote.Manager
	tasks             *tasks.Manager
	token             string
	allowedHosts      map[string]struct{}
	maxUploadBytes    int64
	maxDownloadBytes  int64
	downloadCacheDir  string
	downloadNetwork   *downloadnet.Manager
	proxyCore         *proxycore.Manager
	secrets           *secrets.Service
	profiles          *profiles.Store
	mysql             *mysqlstore.Manager
	preferences       *settings.Manager
	appearance        *appearance.Manager
	appearanceFetcher backgroundFetcher
	mysqlOps          chan struct{}
	mux               *http.ServeMux
}

// New 兼容旧调用方式的入口，等价于只提供 Token 的 NewWithOptions。
func New(store *fsstore.Store, zipper *archive.SevenZip, remotes *remote.Manager, manager *tasks.Manager, token string, static fs.FS) *Server {
	return NewWithOptions(store, zipper, remotes, manager, static, Options{Token: token})
}

// NewWithOptions 组装服务、初始化各子系统并注册路由。
//
// 初始化顺序：Host 白名单（空时默认仅允许本机地址）→ 大小限制默认值 →
// 设置管理器（损坏时记录警告并使用默认值）→ MySQL 管理器（应用功能开关）→
// 代理核心管理器（默认放在设置文件同级的 runtime/mihomo）→ 下载网络管理器 →
// profiles（损坏时先隔离旧文件再重建，避免静默退化为内存存储）→ secrets。
// profiles 恢复出的订阅会在 downloadnet.ConfigureSecrets 中加载。
func NewWithOptions(store *fsstore.Store, zipper *archive.SevenZip, remotes *remote.Manager, manager *tasks.Manager, static fs.FS, options Options) *Server {
	allowed := make(map[string]struct{})
	for _, host := range options.AllowedHosts {
		if normalized := normalizeHostname(host); normalized != "" {
			allowed[normalized] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		allowed["127.0.0.1"] = struct{}{}
		allowed["localhost"] = struct{}{}
		allowed["::1"] = struct{}{}
	}
	maxUpload := options.MaxUploadBytes
	if maxUpload <= 0 {
		maxUpload = 16 << 30
	}
	maxDownload := options.MaxDownloadBytes
	if maxDownload <= 0 {
		maxDownload = 32 << 30
	}
	preferences, err := settings.NewManager(options.SettingsPath)
	if err != nil {
		slog.Warn("settings fallback", "error", err)
	}
	current := preferences.Get()
	appearanceDir := options.AppearanceDir
	if appearanceDir == "" && options.SettingsPath != "" {
		appearanceDir = filepath.Join(filepath.Dir(options.SettingsPath), "appearance")
	}
	appearanceManager, appearanceErr := appearance.NewManager(appearanceDir)
	if appearanceErr != nil {
		slog.Warn("appearance fallback", "error", appearanceErr)
	}
	mysqlManager := mysqlstore.NewManager(current.MaxConnections)
	mysqlManager.Configure(current.MySQLEnabled, current.MySQLWrites, current.AnalysisEnabled, current.MaxConnections)
	coreDirectory := options.ProxyCoreDir
	if coreDirectory == "" {
		coreDirectory = filepath.Join(filepath.Dir(options.SettingsPath), "runtime", "mihomo")
	}
	core := proxycore.NewManager(coreDirectory)
	downloadNetwork := downloadnet.NewManager()
	downloadNetwork.ConfigureCore(core, func() bool { return preferences.Get().FullSubscriptionCore })
	profileStore, profileErr := profiles.NewStore("")
	profilesPath := ""
	if options.SettingsPath != "" {
		profilesPath = filepath.Join(filepath.Dir(options.SettingsPath), "profiles.json")
		profileStore, profileErr = profiles.NewStore(profilesPath)
	}
	if profileErr != nil {
		slog.Warn("profiles fallback", "error", profileErr)
		// 配置文件损坏时先隔离旧文件再重新创建，避免退化为内存存储后把后续保存静默丢弃。
		if profilesPath != "" {
			quarantine := profilesPath + ".corrupt-" + time.Now().Format("20060102-150405")
			if renameErr := os.Rename(profilesPath, quarantine); renameErr == nil {
				slog.Warn("profiles quarantined", "backup", quarantine)
				profileStore, profileErr = profiles.NewStore(profilesPath)
			}
		}
	}
	if profileStore == nil {
		profileStore, _ = profiles.NewStore("")
	}
	secretService := secrets.NewService(nil, func() bool { return options.SettingsPath != "" && preferences.Get().KeyringEnabled })
	downloadNetwork.ConfigureSecrets(secretService, profileStore)
	s := &Server{store: store, archive: zipper, remotes: remotes, tasks: manager, token: options.Token, allowedHosts: allowed, maxUploadBytes: maxUpload, maxDownloadBytes: maxDownload, downloadCacheDir: options.DownloadCacheDir, downloadNetwork: downloadNetwork, proxyCore: core, secrets: secretService, profiles: profileStore, mysql: mysqlManager, preferences: preferences, appearance: appearanceManager, appearanceFetcher: appearance.NewFetcher(), mysqlOps: make(chan struct{}, 2), mux: http.NewServeMux()}
	s.routes(static)
	return s
}

// ServeHTTP 是所有请求的安全入口与分发点。
//
// 请求顺序（任一步失败立即返回）：
//  1. 注入 request ID、安全响应头（CSP 等），并注册 panic 恢复；
//  2. 校验 Host 是否在允许列表，抵御 DNS rebinding；带 Origin 时校验同源，
//     校验 Sec-Fetch-Site，抵御跨站请求；
//  3. 可选 Bearer Token 校验：设置了 token 时除 /api/health 外的 /api 请求必须携带，
//     使用常量时间比较；
//  4. 对写 API 要求自定义头 X-GoFile-Request: 1，JSON 接口必须使用 application/json，
//     作为额外的 CSRF 防护；
//  5. MySQL 请求通过容量为 2 的信号量限流，满载返回 429；
//  6. 交给 mux 并记录方法、路径与耗时。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := randomID(8)
	w.Header().Set("X-Request-ID", requestID)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; media-src 'self' blob:; frame-src 'self' blob:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	start := time.Now()
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("request panic", "requestID", requestID, "panic", recovered, "stack", string(debug.Stack()))
			writeError(w, errors.New("服务器内部错误"), http.StatusInternalServerError)
		}
	}()
	if !s.validHost(r.Host) {
		writeError(w, errors.New("请求主机不在允许列表中"), http.StatusForbidden)
		return
	}
	if r.Header.Get("Origin") != "" && !sameOrigin(r) {
		writeError(w, errors.New("拒绝跨站请求"), http.StatusForbidden)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "same-site" && site != "none" {
		writeError(w, errors.New("拒绝跨站请求"), http.StatusForbidden)
		return
	}
	authorized := s.authorized(r)
	if s.token != "" && strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/health" && !authorized {
		writeError(w, errors.New("访问令牌无效"), http.StatusUnauthorized)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") && r.Method != http.MethodGet && r.Method != http.MethodHead && !authorized {
		if r.Header.Get(requestHeader) != "1" {
			writeError(w, errors.New("缺少本机写请求校验头"), http.StatusForbidden)
			return
		}
		if jsonEndpoint(r) && !hasJSONContentType(r.Header.Get("Content-Type")) {
			writeError(w, errors.New("请求必须使用 application/json"), http.StatusUnsupportedMediaType)
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, "/api/mysql/") {
		select {
		case s.mysqlOps <- struct{}{}:
			defer func() { <-s.mysqlOps }()
		default:
			writeError(w, errors.New("MySQL 并发请求已达上限，请稍后重试"), http.StatusTooManyRequests)
			return
		}
	}
	s.mux.ServeHTTP(w, r)
	slog.Info("request", "requestID", requestID, "method", r.Method, "path", r.URL.Path, "duration", time.Since(start))
}

// authorized 校验 Authorization: Bearer <token>。token 为空时始终返回 false
// （此情形下仅回环监听被允许，写请求仍受自定义头与同源检查保护）。
func (s *Server) authorized(r *http.Request) bool {
	if s.token == "" {
		return false
	}
	actual := r.Header.Get("Authorization")
	expected := "Bearer " + s.token
	return len(actual) == len(expected) && subtle.ConstantTimeCompare([]byte(actual), []byte(expected)) == 1
}

// validHost 判断请求 Host（含端口）是否在允许的主机列表中。
func (s *Server) validHost(hostport string) bool {
	host := normalizeHostname(hostport)
	if host == "" {
		return false
	}
	_, ok := s.allowedHosts[host]
	return ok
}

// normalizeHostname 去掉端口/方括号、校验非法字符并转小写，
// 用于 Host 与 Origin 比较前的规范化。
func normalizeHostname(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		hostport = host
	} else if strings.HasPrefix(hostport, "[") && strings.HasSuffix(hostport, "]") {
		hostport = strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
	}
	if hostport == "" || strings.ContainsAny(hostport, "/\\@#?") {
		return ""
	}
	return strings.ToLower(strings.TrimSuffix(hostport, "."))
}

// sameOrigin 比较 Origin 与当前请求的 Host/协议，并把默认端口规范化后比较；
// 拒绝带用户信息、路径非空或协议不匹配的 Origin。
func sameOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || origin.User != nil || origin.Host == "" || (origin.Path != "" && origin.Path != "/") {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return strings.EqualFold(origin.Scheme, scheme) && canonicalAddress(origin.Host, origin.Scheme) == canonicalAddress(r.Host, scheme)
}

func canonicalAddress(hostport, scheme string) string {
	host := normalizeHostname(hostport)
	if host == "" {
		return ""
	}
	port := ""
	if _, value, err := net.SplitHostPort(hostport); err == nil {
		port = value
	}
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

func jsonEndpoint(r *http.Request) bool {
	if r.URL.Path == "/api/file" || r.URL.Path == "/api/remote/file" || strings.HasPrefix(r.URL.Path, "/api/tasks/") {
		return false
	}
	if r.Method == http.MethodPut && (r.URL.Path == "/api/appearance/backgrounds/current" || strings.HasPrefix(r.URL.Path, "/api/appearance/branding/")) {
		return false
	}
	return r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch
}

func hasJSONContentType(value string) bool {
	mediaType, _, err := mime.ParseMediaType(value)
	return err == nil && strings.EqualFold(mediaType, "application/json")
}

// routes 注册所有 REST API 路由与静态文件回退路由。Go 1.22+ ServeMux 的方法/路径
// 模式限制了每个接口可用的 HTTP 方法；通配路由在处理器内部再按方法分支。
func (s *Server) routes(static fs.FS) {
	s.mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "archiveEngine": "ip7z/7zip", "rarCreate": false})
	})
	s.mux.HandleFunc("GET /api/config", s.handleConfig)
	s.mux.HandleFunc("GET /api/list", s.handleList)
	s.mux.HandleFunc("GET /api/search", s.handleSearch)
	s.mux.HandleFunc("GET /api/search/global", s.handleGlobalSearch)
	s.mux.HandleFunc("/api/file", s.handleFile)
	s.mux.HandleFunc("POST /api/operation", s.handleOperation)
	s.mux.HandleFunc("POST /api/download", s.handleDownload)
	s.mux.HandleFunc("POST /api/downloads", s.handleDownloadCreate)
	s.mux.HandleFunc("/api/downloads/subscriptions", s.handleDownloadSubscriptions)
	s.mux.HandleFunc("/api/downloads/core", s.handleDownloadCore)
	s.mux.HandleFunc("POST /api/archive/compress", s.handleCompress)
	s.mux.HandleFunc("POST /api/archive/extract", s.handleExtract)
	s.mux.HandleFunc("GET /api/iso/list", s.handleISOList)
	s.mux.HandleFunc("GET /api/iso/file", s.handleISOFile)
	s.mux.HandleFunc("GET /api/tasks", s.handleTasks)
	s.mux.HandleFunc("/api/tasks/{id}", s.handleTask)
	s.mux.HandleFunc("/api/remotes", s.handleRemotes)
	s.mux.HandleFunc("DELETE /api/remotes/{id}", s.handleRemoteDelete)
	s.mux.HandleFunc("GET /api/remote/list", s.handleRemoteList)
	s.mux.HandleFunc("/api/remote/file", s.handleRemoteFile)
	s.mux.HandleFunc("POST /api/remote/operation", s.handleRemoteOperation)
	s.mux.HandleFunc("GET /api/mysql/capabilities", s.handleMySQLCapabilities)
	s.mux.HandleFunc("/api/mysql/connections", s.handleMySQLConnections)
	s.mux.HandleFunc("DELETE /api/mysql/connections/{id}", s.handleMySQLDisconnect)
	s.mux.HandleFunc("GET /api/mysql/databases", s.handleMySQLDatabases)
	s.mux.HandleFunc("GET /api/mysql/tables", s.handleMySQLTables)
	s.mux.HandleFunc("GET /api/mysql/metadata", s.handleMySQLMetadata)
	s.mux.HandleFunc("/api/mysql/rows", s.handleMySQLRows)
	s.mux.HandleFunc("POST /api/mysql/query", s.handleMySQLQuery)
	s.mux.HandleFunc("POST /api/mysql/execute", s.handleMySQLExecute)
	s.mux.HandleFunc("GET /api/mysql/relations", s.handleMySQLRelations)
	s.mux.HandleFunc("GET /api/mysql/profile", s.handleMySQLProfile)
	s.mux.HandleFunc("GET /api/mysql/heatmap", s.handleMySQLHeatmap)
	s.mux.HandleFunc("GET /api/mysql/distribution", s.handleMySQLDistribution)
	s.mux.HandleFunc("/api/settings", s.handleSettings)
	s.mux.HandleFunc("/api/appearance", s.handleAppearance)
	s.mux.HandleFunc("POST /api/appearance/reset", s.handleAppearanceReset)
	s.mux.HandleFunc("POST /api/appearance/backgrounds/fetch", s.handleAppearanceFetch)
	s.mux.HandleFunc("/api/appearance/backgrounds/current", s.handleAppearanceCurrent)
	s.mux.HandleFunc("/api/appearance/backgrounds/history/{id}/apply", s.handleAppearanceHistoryApply)
	s.mux.HandleFunc("/api/appearance/backgrounds/history/{id}", s.handleAppearanceHistory)
	s.mux.HandleFunc("/api/appearance/branding/{slot}", s.handleAppearanceBranding)
	s.mux.HandleFunc("POST /api/profiles/{kind}/{id}/reconnect", s.handleProfileReconnect)
	s.mux.HandleFunc("DELETE /api/profiles/{kind}/{id}", s.handleProfileDelete)
	s.mux.Handle("/", http.FileServer(http.FS(static)))
}

// handleConfig 返回前端启动所需的配置：本地根路径、起始路径、
// 支持的压缩/解压格式、文本预览与上传/下载大小限制。
func (s *Server) handleConfig(w http.ResponseWriter, _ *http.Request) {
	startPath := ""
	if home, err := os.UserHomeDir(); err == nil {
		if relative, err := s.store.Relative(home); err == nil {
			startPath = relative
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": "GoFile", "rootName": "本地文件", "rootPath": s.store.Root(), "startPath": startPath, "archiveFormats": []string{"zip", "7z", "tar"}, "extractFormats": []string{"zip", "7z", "rar", "tar"}, "rarCreate": false, "textPreviewLimit": 8 << 20, "maxUploadBytes": s.maxUploadBytes, "maxDownloadBytes": s.maxDownloadBytes})
}

func (s *Server) handleTasks(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.tasks.List())
}

func (s *Server) handleTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.Method == http.MethodPost {
		if !s.tasks.Cancel(id) {
			writeError(w, os.ErrNotExist, http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	task, ok := s.tasks.Get(id)
	if !ok {
		writeError(w, os.ErrNotExist, http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func randomID(size int) string {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// decodeJSON 解码单个 JSON 请求体（最多 64 KiB），拒绝未知字段与尾随内容。
// 失败时已写入 400 响应并返回 false。
func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeError(w, errors.New("请求数据无效"), http.StatusBadRequest)
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeError(w, errors.New("请求数据只能包含一个 JSON 对象"), http.StatusBadRequest)
		return false
	}
	return true
}

// writeJSON 写入 JSON 响应；编码错误被忽略（响应头已发送）。
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// writeError 记录 5xx 错误日志并返回对外的错误 JSON；具体错误细节只通过
// publicError 有选择地暴露，避免泄露文件系统路径、内部 URL 或驱动细节。
func writeError(w http.ResponseWriter, err error, status int) {
	if status >= 500 {
		slog.Error("request failed", "error", err)
	}
	writeJSON(w, status, map[string]any{"error": publicError(err, status)})
}

// publicError 把内部错误映射为面向前端的安全消息：
// 路径越界、冲突、不存在、权限、取消、超时、上传超限等映射为固定文案；
// 归档错误与包含临时目录路径的错误也被隐藏；其余 4xx 消息直接返回。
func publicError(err error, status int) string {
	var maxBytes *http.MaxBytesError
	if errors.As(err, &maxBytes) {
		return "上传超过单次大小限制"
	}
	switch {
	case errors.Is(err, fsstore.ErrInvalidPath):
		return "路径无效、超出管理范围或指向不允许的位置"
	case errors.Is(err, fsstore.ErrConflict), errors.Is(err, os.ErrExist):
		return "目标已存在"
	case errors.Is(err, fsstore.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return "文件或目录不存在"
	case errors.Is(err, os.ErrPermission):
		return "操作系统拒绝了访问，请检查目录权限和完全磁盘访问授权"
	case errors.Is(err, context.Canceled):
		return "操作已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return "操作超时"
	case status >= 500:
		return "服务器无法完成操作"
	}
	var pathError *os.PathError
	var linkError *os.LinkError
	var urlError *url.Error
	if errors.As(err, &pathError) || errors.As(err, &linkError) || errors.As(err, &urlError) {
		return "操作失败，请检查路径、权限和可用空间"
	}
	message := err.Error()
	if strings.HasPrefix(message, "7-Zip:") {
		return "归档操作失败，请检查归档格式、权限和可用空间"
	}
	if strings.Contains(message, "/var/folders/") || strings.Contains(message, "/tmp/") {
		return "操作失败，请检查路径、权限和可用空间"
	}
	return message
}

// publicTaskError 在后台任务返回前把错误转换为安全文案，
// 同时保留 errorStatus 对状态码的推导。
func publicTaskError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(publicError(err, errorStatus(err)))
}

func methodNotAllowed(w http.ResponseWriter) {
	writeError(w, errors.New("请求方法不支持"), http.StatusMethodNotAllowed)
}

// errorStatus 把内部错误映射为 HTTP 状态码，与 publicError 的映射保持一致。
func errorStatus(err error) int {
	var maxBytes *http.MaxBytesError
	if errors.As(err, &maxBytes) {
		return http.StatusRequestEntityTooLarge
	}
	switch {
	case errors.Is(err, fsstore.ErrInvalidPath):
		return http.StatusForbidden
	case errors.Is(err, fsstore.ErrConflict), errors.Is(err, os.ErrExist):
		return http.StatusConflict
	case errors.Is(err, fsstore.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return http.StatusNotFound
	case errors.Is(err, os.ErrPermission):
		return http.StatusForbidden
	case errors.Is(err, context.Canceled):
		return http.StatusRequestTimeout
	case errors.Is(err, tasks.ErrTooMany):
		return http.StatusTooManyRequests
	default:
		return http.StatusBadRequest
	}
}
