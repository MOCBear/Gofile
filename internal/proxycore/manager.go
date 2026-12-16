package proxycore

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"gofile/internal/downloadnet"

	"gopkg.in/yaml.v3"
)

type Status struct {
	Installed bool   `json:"installed"`
	Version   string `json:"version"`
}

// Manager 管理完整订阅核心（Mihomo）的安装、启动与关闭。
// installMu 串行化安装流程；mu 保护进程表与 closed 标志；
// rootContext 在 Close 时取消，用于终止所有子进程。
type Manager struct {
	directory   string
	releaseURL  string
	artifact    *releaseArtifact
	rootContext context.Context
	cancel      context.CancelFunc
	installMu   sync.Mutex
	mu          sync.Mutex
	processes   map[*coreProcess]struct{}
	closed      bool
}

type coreProcess struct {
	manager   *Manager
	command   *exec.Cmd
	directory string
	waitDone  chan struct{}
	waitErr   error
	closeOnce sync.Once
	closeErr  error
}

// NewManager 创建核心管理器并初始化根 context；directory 为核心可执行文件与
// 临时运行目录所在目录。
func NewManager(directory string) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{directory: directory, releaseURL: "https://api.github.com/repos/MetaCubeX/mihomo/releases/assets", rootContext: ctx, cancel: cancel, processes: make(map[*coreProcess]struct{})}
}

func (m *Manager) Status() Status {
	return Status{Installed: m.Installed(), Version: coreVersion}
}

func (m *Manager) Installed() bool {
	info, err := os.Lstat(m.binaryPath())
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o100 != 0
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// Start 为需要完整核心的节点启动一个独立的回环代理进程。
// 它会校验节点标记、管理器状态与可执行文件，然后最多尝试 3 次启动；
// 每次尝试使用随机端口与随机认证凭据，等待端口可连接后返回 Connection。
// 调用方必须在使用完毕后 Close 返回的连接，或由 Manager.Close 统一清理。
func (m *Manager) Start(ctx context.Context, node downloadnet.Node) (*downloadnet.Connection, error) {
	if !node.RequiresCore || !node.Supported || node.Raw == nil {
		return nil, errors.New("所选节点不需要或不能使用完整订阅核心")
	}
	if m.isClosed() {
		return nil, errors.New("核心管理器已关闭")
	}
	if err := m.verifyExecutable(); err != nil {
		return nil, err
	}
	var lastErr error
	for range 3 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		connection, err := m.startOnce(ctx, node)
		if err == nil {
			return connection, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("完整订阅核心启动失败: %w", lastErr)
}

// startOnce 启动单个核心进程并等待就绪。
//
// 配置强制 mixed-port 仅绑定 127.0.0.1、关闭 allow-lan/TUN/DNS/外部控制器与
// 持久化选择，只包含所选节点与一条 MATCH 规则，并启用随机用户名密码认证。
// 进程 stdout/stderr 被丢弃，避免占用管道；context 取消或 10 秒超时都会
// 终止进程并删除运行目录。
func (m *Manager) startOnce(ctx context.Context, node downloadnet.Node) (*downloadnet.Connection, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		return nil, err
	}
	runDirectory, err := os.MkdirTemp(m.directory, ".run-*")
	if err != nil {
		return nil, err
	}
	username, err := randomCredential()
	if err != nil {
		os.RemoveAll(runDirectory)
		return nil, err
	}
	password, err := randomCredential()
	if err != nil {
		os.RemoveAll(runDirectory)
		return nil, err
	}
	configuration := map[string]any{
		"mixed-port":          port,
		"allow-lan":           false,
		"bind-address":        "127.0.0.1",
		"mode":                "rule",
		"log-level":           "warning",
		"external-controller": "",
		"profile":             map[string]any{"store-selected": false, "store-fake-ip": false},
		"tun":                 map[string]any{"enable": false},
		"dns":                 map[string]any{"enable": false},
		"authentication":      []string{username + ":" + password},
		"proxies":             []map[string]any{node.Raw},
		"proxy-groups":        []map[string]any{{"name": "GOFILE", "type": "select", "proxies": []string{node.Name}}},
		"rules":               []string{"MATCH,GOFILE"},
	}
	data, err := yaml.Marshal(configuration)
	if err != nil {
		os.RemoveAll(runDirectory)
		return nil, errors.New("无法生成核心配置")
	}
	configPath := filepath.Join(runDirectory, "config.yaml")
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		os.RemoveAll(runDirectory)
		return nil, err
	}
	commandContext, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.rootContext, cancel)
	command := exec.CommandContext(commandContext, m.binaryPath(), "-d", runDirectory, "-f", configPath)
	command.Stdout = nil
	command.Stderr = nil
	process := &coreProcess{manager: m, command: command, directory: runDirectory, waitDone: make(chan struct{})}
	process.command.Cancel = func() error {
		if process.command.Process == nil {
			return nil
		}
		return process.command.Process.Kill()
	}
	if err := command.Start(); err != nil {
		stop()
		cancel()
		os.RemoveAll(runDirectory)
		return nil, errors.New("无法启动完整订阅核心")
	}
	go func() {
		process.waitErr = command.Wait()
		close(process.waitDone)
		stop()
		cancel()
	}()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = process.close()
		return nil, errors.New("核心管理器已关闭")
	}
	m.processes[process] = struct{}{}
	m.mu.Unlock()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	timer := time.NewTicker(50 * time.Millisecond)
	defer timer.Stop()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = process.close()
			return nil, ctx.Err()
		case <-process.waitDone:
			_ = process.close()
			return nil, errors.New("核心进程提前退出")
		case <-timeout.C:
			_ = process.close()
			return nil, errors.New("等待核心回环端口超时")
		case <-timer.C:
			connection, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
			if err == nil {
				connection.Close()
				httpProxy := &url.URL{Scheme: "http", Host: address, User: url.UserPassword(username, password)}
				socksProxy := &url.URL{Scheme: "socks5", Host: address, User: url.UserPassword(username, password)}
				return downloadnet.NewConnection(httpProxy, socksProxy, process.close), nil
			}
		}
	}
}

func randomCredential() (string, error) {
	data := make([]byte, 18)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func (p *coreProcess) close() error {
	p.closeOnce.Do(func() {
		select {
		case <-p.waitDone:
		default:
			if p.command.Process != nil {
				_ = p.command.Process.Kill()
			}
			timer := time.NewTimer(5 * time.Second)
			select {
			case <-p.waitDone:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			case <-timer.C:
				p.closeErr = errors.New("核心进程退出超时")
			}
		}
		p.closeErr = errors.Join(p.closeErr, os.RemoveAll(p.directory))
		p.manager.mu.Lock()
		delete(p.manager.processes, p)
		p.manager.mu.Unlock()
	})
	return p.closeErr
}

func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	processes := make([]*coreProcess, 0, len(m.processes))
	for process := range m.processes {
		processes = append(processes, process)
	}
	m.mu.Unlock()
	m.cancel()
	var result error
	for _, process := range processes {
		result = errors.Join(result, process.close())
	}
	return result
}

func (m *Manager) ActiveProcesses() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.processes)
}
