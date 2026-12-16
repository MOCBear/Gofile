package proxycore

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	coreVersion       = "v1.19.35"
	maxCoreDownload   = 32 << 20
	maxCoreExecutable = 96 << 20
)

type releaseArtifact struct {
	name             string
	apiID            string
	compressedSHA256 string
	executableSHA256 string
}

var releaseArtifacts = map[string]releaseArtifact{
	"darwin/arm64": {name: "mihomo-darwin-arm64-" + coreVersion + ".gz", apiID: "869492457", compressedSHA256: "82964a173f0c8741e22cf361dd9b78da1e8840c02ec0a1af6b5aa849a684aed7", executableSHA256: "059cdc6ea7b10b4fdbf61be6541160a833a095f53ba1618aec3363a8c37c0f05"},
	"darwin/amd64": {name: "mihomo-darwin-amd64-v1-" + coreVersion + ".gz", apiID: "869492469", compressedSHA256: "567882f7d0d037947046a572c5c89e647f9e1fb4d66274f6ecb3d31e880acc4d", executableSHA256: "4b60d500df44067371a76365a9d1538640274d8f39322b5d4a077604ea182aca"},
}

type Progress func(message string, percent float64)

func currentArtifact() (releaseArtifact, error) {
	artifact, ok := releaseArtifacts[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return releaseArtifact{}, errors.New("当前操作系统或 CPU 暂无经过校验的 Mihomo 核心")
	}
	return artifact, nil
}

// Install 下载并安装固定版本的完整订阅核心。
//
// 仅支持白名单中的平台/版本；已安装时直接返回成功。下载前用 installMu 串行化，
// 下载后校验压缩包 SHA256、解压并再次校验可执行文件 SHA256，最后 chmod 0700
// 并原子重命名到运行目录。整体受调用方 context 与 5 分钟超时约束。
func (m *Manager) Install(ctx context.Context, progress Progress) error {
	if progress == nil {
		progress = func(string, float64) {}
	}
	artifact, err := currentArtifact()
	if err != nil {
		return err
	}
	if m.artifact != nil {
		artifact = *m.artifact
	}
	m.installMu.Lock()
	defer m.installMu.Unlock()
	if m.isClosed() {
		return errors.New("核心管理器已关闭")
	}
	if m.Installed() {
		progress("完整订阅核心已安装", 100)
		return nil
	}
	if err := os.MkdirAll(m.directory, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	stop := context.AfterFunc(m.rootContext, cancel)
	defer func() {
		stop()
		cancel()
	}()
	progress("正在下载完整订阅核心", 0)
	compressedName, err := m.download(ctx, artifact)
	if err != nil {
		return err
	}
	defer os.Remove(compressedName)
	return m.installCompressed(compressedName, artifact, progress)
}

// download 获取核心压缩包。优先使用 Go HTTP 客户端（不走环境代理，强制 IPv4，
// 限制响应大小 32 MiB、重定向次数与协议）；Go 下载失败时回退到系统 curl，
// 同样限制尺寸与协议，且不经过 shell。下载结果只是临时压缩包，后续仍需摘要校验。
func (m *Manager) download(ctx context.Context, artifact releaseArtifact) (string, error) {
	assetName := artifact.name
	if artifact.apiID != "" {
		assetName = artifact.apiID
	}
	address := strings.TrimRight(m.releaseURL, "/") + "/" + assetName
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", errors.New("核心下载地址无效")
	}
	request.Header.Set("User-Agent", "GoFile/1.0")
	request.Header.Set("Accept-Encoding", "identity")
	request.Header.Set("Accept", "application/octet-stream")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ForceAttemptHTTP2 = false
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, _, address string) (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp4", address)
	}
	transport.ResponseHeaderTimeout = 30 * time.Second
	transport.MaxResponseHeaderBytes = 32 << 10
	defer transport.CloseIdleConnections()
	secureRelease := strings.HasPrefix(m.releaseURL, "https://")
	client := &http.Client{Transport: transport, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("核心下载重定向次数过多")
		}
		if request.URL.Host == "" || secureRelease && request.URL.Scheme != "https" || !secureRelease && request.URL.Scheme != "http" && request.URL.Scheme != "https" {
			return errors.New("核心下载重定向地址无效")
		}
		return nil
	}}
	compressed, err := os.CreateTemp(m.directory, ".core-download-*")
	if err != nil {
		return "", err
	}
	name := compressed.Name()
	keep := false
	defer func() {
		compressed.Close()
		if !keep {
			os.Remove(name)
		}
	}()
	response, err := client.Do(request)
	if err == nil {
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return "", fmt.Errorf("核心下载服务器返回 HTTP %d", response.StatusCode)
		}
		if response.ContentLength > maxCoreDownload {
			return "", errors.New("核心压缩包超过大小限制")
		}
		written, copyErr := io.Copy(compressed, io.LimitReader(response.Body, maxCoreDownload+1))
		if copyErr != nil {
			return "", copyErr
		}
		if written > maxCoreDownload {
			return "", errors.New("核心压缩包超过大小限制")
		}
		if err := compressed.Close(); err != nil {
			return "", err
		}
		keep = true
		return name, nil
	}
	slog.Warn("Go core download failed; trying system curl", "error", err)
	if err := compressed.Close(); err != nil {
		return "", err
	}
	if err := downloadWithCurl(ctx, address, name, secureRelease); err != nil {
		return "", errors.New("完整订阅核心下载失败")
	}
	keep = true
	return name, nil
}

func downloadWithCurl(ctx context.Context, address, output string, httpsOnly bool) error {
	binary, err := exec.LookPath("curl")
	if err != nil {
		return errors.New("系统没有可用的 curl 回退下载器")
	}
	arguments := []string{"--fail", "--location", "--silent", "--show-error", "--connect-timeout", "30", "--max-time", "300", "--max-redirs", "10", "--header", "Accept: application/octet-stream", "--user-agent", "GoFile/1.0", "--output", output}
	if httpsOnly {
		arguments = append(arguments, "--proto", "=https", "--proto-redir", "=https")
	}
	arguments = append(arguments, "--url", address)
	command := exec.CommandContext(ctx, binary, arguments...)
	command.Stdout = nil
	command.Stderr = nil
	if err := command.Run(); err != nil {
		return err
	}
	info, err := os.Stat(output)
	if err != nil || info.Size() == 0 || info.Size() > maxCoreDownload {
		return errors.New("curl 下载内容为空或超过大小限制")
	}
	return nil
}

// installCompressed 校验压缩包摘要，解压到临时文件并限制可执行文件大小，
// 再校验可执行文件 SHA256、赋予 0700 权限并原子替换到 binaryPath。
// 中途失败会删除临时文件，不会留下未校验的可执行文件。
func (m *Manager) installCompressed(compressedName string, artifact releaseArtifact, progress Progress) error {
	compressedHash, err := fileSHA256(compressedName, maxCoreDownload)
	if err != nil {
		return err
	}
	if !hashMatches(compressedHash, artifact.compressedSHA256) {
		return errors.New("核心压缩包 SHA256 校验失败")
	}
	compressed, err := os.Open(compressedName)
	if err != nil {
		return err
	}
	reader, err := gzip.NewReader(compressed)
	if err != nil {
		compressed.Close()
		return errors.New("核心压缩格式无效")
	}
	executable, err := os.CreateTemp(m.directory, ".core-install-*")
	if err != nil {
		reader.Close()
		compressed.Close()
		return err
	}
	executableName := executable.Name()
	defer os.Remove(executableName)
	executableHash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(executable, executableHash), io.LimitReader(reader, maxCoreExecutable+1))
	gzipErr := reader.Close()
	gzipCloseErr := compressed.Close()
	syncErr := executable.Sync()
	executableErr := executable.Close()
	if written > maxCoreExecutable {
		return errors.New("核心可执行文件超过大小限制")
	}
	if err := errors.Join(copyErr, gzipErr, gzipCloseErr, syncErr, executableErr); err != nil {
		return err
	}
	if !hashMatches(executableHash.Sum(nil), artifact.executableSHA256) {
		return errors.New("核心可执行文件 SHA256 校验失败")
	}
	if err := os.Chmod(executableName, 0o700); err != nil {
		return err
	}
	progress("正在校验并安装完整订阅核心", 95)
	if err := os.Rename(executableName, m.binaryPath()); err != nil {
		return err
	}
	progress("完整订阅核心已安装", 100)
	return nil
}

func fileSHA256(path string, maximum int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, maximum+1))
	if err != nil {
		return nil, err
	}
	if written > maximum {
		return nil, errors.New("核心文件超过大小限制")
	}
	return hash.Sum(nil), nil
}

// verifyExecutable 在每次启动核心前校验已安装文件是普通可执行文件且 SHA256
// 与当前平台白名单一致，防止被替换或损坏的核心被启动。
func (m *Manager) verifyExecutable() error {
	artifact, err := currentArtifact()
	if err != nil {
		return err
	}
	if m.artifact != nil {
		artifact = *m.artifact
	}
	info, err := os.Lstat(m.binaryPath())
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0 {
		return errors.New("核心文件不存在或权限无效")
	}
	hash, err := fileSHA256(m.binaryPath(), maxCoreExecutable)
	if err != nil {
		return err
	}
	if !hashMatches(hash, artifact.executableSHA256) {
		return errors.New("已安装核心的校验值不匹配，请重新安装")
	}
	return nil
}

func hashMatches(actual []byte, expected string) bool {
	decoded, err := hex.DecodeString(expected)
	return err == nil && subtle.ConstantTimeCompare(actual, decoded) == 1
}

func (m *Manager) binaryPath() string {
	name := "mihomo-" + coreVersion
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(m.directory, name)
}
