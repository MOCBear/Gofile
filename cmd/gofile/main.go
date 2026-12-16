// Command gofile 启动 GoFile 本地文件与 MySQL 管理工作台。
//
// 启动流程：
//   - 解析命令行参数，确定监听地址、管理根目录、访问令牌、上传/下载上限、
//     任务并发、远程连接数、归档限制、设置文件与下载缓存目录；
//   - 非回环地址监听必须提供令牌（-token、GOFILE_TOKEN 或权限受限的 -token-file）；
//   - 初始化本地存储、7-Zip 封装、远程管理器、任务队列与 HTTP 服务；
//   - 监听 TCP 并优雅关闭：收到 SIGINT/SIGTERM 后先关闭远程连接与任务队列，
//     再在 10 秒内关闭 HTTP 服务；-open 时尝试打开系统浏览器。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"gofile/internal/archive"
	"gofile/internal/fsstore"
	"gofile/internal/remote"
	"gofile/internal/server"
	"gofile/internal/tasks"
	"gofile/web"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP 监听地址")
	root := flag.String("root", "/", "本地文件管理根目录")
	openBrowser := flag.Bool("open", false, "启动后打开浏览器")
	sevenZip := flag.String("sevenzip", "7zz", "ip7z/7zip 的 7zz 可执行文件路径")
	tokenFlag := flag.String("token", "", "API 访问令牌（建议使用 GOFILE_TOKEN 或 -token-file）")
	tokenFile := flag.String("token-file", "", "仅当前用户可读的 API 令牌文件")
	settingsFile := flag.String("settings", "", "非敏感设置文件路径（默认用户配置目录）")
	downloadCache := flag.String("download-cache", "", "断点续传缓存目录（默认用户缓存目录）")
	maxUpload := flag.Int64("max-upload", 16<<30, "单次上传最大字节数")
	maxDownload := flag.Int64("max-download", 32<<30, "单个链接或 BT 下载最大字节数")
	maxRunningTasks := flag.Int("max-running-tasks", 1, "同时运行的后台任务上限")
	taskHistory := flag.Int("task-history", 64, "保留的终态任务数量")
	maxRemotes := flag.Int("max-remotes", 4, "远程位置连接上限")
	archiveEntries := flag.Int("archive-entries", 5000, "归档最大条目数")
	archiveListSize := flag.Int64("archive-list-size", 8<<20, "归档列表输出最大字节数")
	archiveExtractSize := flag.Int64("archive-extract-size", 32<<30, "归档最大展开字节数")
	archiveRatio := flag.Int64("archive-ratio", 1000, "归档最大声明压缩比")
	flag.Parse()

	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		fatal(err)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	loopback := host == "localhost" || (ip != nil && ip.IsLoopback())
	token, err := resolveToken(*tokenFlag, *tokenFile)
	if err != nil {
		fatal(err)
	}
	if !loopback && token == "" {
		fatal(errors.New("非回环监听必须通过 GOFILE_TOKEN、-token-file 或 -token 设置访问令牌"))
	}
	store, err := fsstore.New(*root)
	if err != nil {
		fatal(err)
	}
	zipper, err := archive.NewWithLimits(*sevenZip, archive.Limits{MaxEntries: *archiveEntries, MaxListBytes: *archiveListSize, MaxExtractBytes: *archiveExtractSize, MaxCompressionRatio: *archiveRatio})
	if err != nil {
		fatal(err)
	}
	remoteManager := remote.NewManagerWithLimit(*maxRemotes)
	taskManager := tasks.NewManagerWithLimits(*maxRunningTasks, *taskHistory)
	configDir, err := os.UserConfigDir()
	if err != nil {
		fatal(err)
	}
	settingsPath := filepath.Join(configDir, "GoFile", "settings.json")
	if *settingsFile != "" {
		settingsPath = *settingsFile
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		fatal(err)
	}
	downloadCacheDir := *downloadCache
	if downloadCacheDir == "" {
		downloadCacheDir = filepath.Join(cacheDir, "GoFile", "downloads")
	}
	appearanceDir := filepath.Join(filepath.Dir(settingsPath), "appearance")
	handler := server.NewWithOptions(store, zipper, remoteManager, taskManager, web.FS(), server.Options{Token: token, AllowedHosts: allowedHosts(host), MaxUploadBytes: *maxUpload, MaxDownloadBytes: *maxDownload, DownloadCacheDir: downloadCacheDir, SettingsPath: settingsPath, AppearanceDir: appearanceDir})
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		fatal(err)
	}
	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 15 * time.Second, ReadTimeout: 30 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		remoteManager.Close()
		handler.Close()
		taskManager.Close()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()
	url := browserURL(listener.Addr().String())
	slog.Info("GoFile 已启动", "url", url, "root", store.Root(), "archive", zipper.Binary)
	if *openBrowser {
		go openURL(url)
	}
	if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal(err)
	}
}

// resolveToken 按优先级解析访问令牌：命令行 -token > GOFILE_TOKEN > -token-file。
// 令牌文件在非 Windows 平台要求权限不向组/其他用户开放（mode&077==0），
// 读取后去除首尾空白并拒绝空文件。
func resolveToken(flagValue, filename string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if value := os.Getenv("GOFILE_TOKEN"); value != "" {
		return value, nil
	}
	if filename == "" {
		return "", nil
	}
	info, err := os.Stat(filename)
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("令牌文件权限必须仅允许当前用户读写（例如 chmod 600）")
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("令牌文件不能为空")
	}
	return token, nil
}

// allowedHosts 构建允许的 Host 白名单：总是包含 localhost、127.0.0.1 和 ::1；
// 当监听地址为通配地址时还会加入本机主机名与所有网卡 IP，便于通过局域网地址访问。
// 通配地址本身（0.0.0.0 / ::）不会加入列表，避免任意 Host 通过校验。
func allowedHosts(configured string) []string {
	seen := make(map[string]struct{})
	var hosts []string
	add := func(host string) {
		host = strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
		if host == "" || host == "0.0.0.0" || host == "::" {
			return
		}
		if _, ok := seen[host]; ok {
			return
		}
		seen[host] = struct{}{}
		hosts = append(hosts, host)
	}
	add(configured)
	add("localhost")
	add("127.0.0.1")
	add("::1")
	if configured == "" || configured == "0.0.0.0" || configured == "::" {
		if hostname, err := os.Hostname(); err == nil {
			add(hostname)
		}
		if addresses, err := net.InterfaceAddrs(); err == nil {
			for _, address := range addresses {
				if network, ok := address.(*net.IPNet); ok {
					add(network.IP.String())
				}
			}
		}
	}
	return hosts
}

// browserURL 把监听地址转换为浏览器可访问的 URL：通配地址替换为 127.0.0.1，
// 并正确拼回 IPv6 方括号与端口。
func browserURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	if host == "" || host == "::" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(strings.Trim(host, "[]"), port)
}

// openURL 尝试调用平台默认浏览器打开启动 URL；失败只记录警告，不影响服务运行。
func openURL(url string) {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.Command("open", url)
	case "windows":
		command = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		command = exec.Command("xdg-open", url)
	}
	if err := command.Start(); err != nil {
		slog.Warn("无法自动打开浏览器", "error", err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "GoFile:", err)
	os.Exit(1)
}
