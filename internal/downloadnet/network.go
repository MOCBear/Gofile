package downloadnet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"
)

type Selection struct {
	Mode           string `json:"mode,omitempty"`
	ProxyURL       string `json:"proxyUrl,omitempty"`
	SubscriptionID string `json:"subscriptionId,omitempty"`
	NodeID         string `json:"nodeId,omitempty"`
	SecretRef      string `json:"secretRef,omitempty"`
}

// Core 是完整订阅核心管理器（proxycore）向 downloadnet 暴露的最小接口：
// 为需要核心的节点启动一个带认证的回环代理，并在服务关闭时清理进程。
type Core interface {
	Start(context.Context, Node) (*Connection, error)
	Close() error
}

// Connection 描述一次任务可用的代理连接。
// HTTPProxy/SOCKSProxy 为 nil 表示直连；Fingerprint 把代理身份纳入续传缓存隔离键，
// Label 用于任务进度消息；close 用于在任务结束或服务退出时关闭底层资源（如核心进程）。
type Connection struct {
	HTTPProxy   *url.URL
	SOCKSProxy  *url.URL
	Fingerprint string
	Label       string
	close       func() error
	closeOnce   sync.Once
	closeErr    error
}

// DirectConnection 返回不使用任何代理的直连连接；它不会读取 HTTP_PROXY 等环境变量。
func DirectConnection() *Connection {
	return &Connection{Fingerprint: "", Label: "直连"}
}

// NewConnection 根据 HTTP 与 SOCKS5 代理 URL 构造连接，closeFn 在 Close 时调用一次。
func NewConnection(httpProxy, socksProxy *url.URL, closeFn func() error) *Connection {
	return &Connection{HTTPProxy: httpProxy, SOCKSProxy: socksProxy, Label: "完整订阅核心", close: closeFn}
}

// ValidateSelection 校验网络选择模式及组合：
//   - direct 不能带任何代理/订阅字段；
//   - manual 需要 ProxyURL 或 SecretRef 之一，且不能同时指定订阅节点；
//   - subscription 必须同时提供订阅 ID 与节点 ID；
//   - 手动 ProxyURL 必须能解析为 http/https/socks5 代理；
//   - 所有字段都有长度上限。
func ValidateSelection(selection Selection) error {
	mode := selection.Mode
	if mode == "" {
		mode = "direct"
	}
	switch mode {
	case "direct":
		if selection.ProxyURL != "" || selection.SubscriptionID != "" || selection.NodeID != "" || selection.SecretRef != "" {
			return errors.New("直连模式不能包含代理或订阅节点")
		}
	case "manual":
		if selection.SubscriptionID != "" || selection.NodeID != "" {
			return errors.New("手动代理不能同时选择订阅节点")
		}
		if selection.ProxyURL == "" && selection.SecretRef == "" {
			return errors.New("代理地址或秘密引用不能为空")
		}
		if len(selection.SecretRef) > 128 {
			return errors.New("代理秘密引用过长")
		}
		if selection.ProxyURL != "" {
			if _, err := parseProxyURL(selection.ProxyURL, true); err != nil {
				return err
			}
		}
	case "subscription":
		if selection.ProxyURL != "" || selection.SecretRef != "" || selection.SubscriptionID == "" || selection.NodeID == "" {
			return errors.New("订阅模式必须选择一个节点")
		}
		if len(selection.SubscriptionID) > 128 || len(selection.NodeID) > 128 {
			return errors.New("订阅或节点标识过长")
		}
	default:
		return errors.New("下载网络模式无效")
	}
	return nil
}

func parseProxyURL(value string, allowHTTP bool) (*url.URL, error) {
	if len(value) > 4096 || strings.TrimSpace(value) != value || value == "" {
		return nil, errors.New("代理地址无效")
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.Path != "" && parsed.Path != "/" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("代理地址无效")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if allowHTTP && scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" || !allowHTTP && scheme != "socks5" && scheme != "socks5h" {
		return nil, errors.New("仅支持 HTTP、HTTPS 或 SOCKS5 代理")
	}
	if parsed.Scheme != scheme || strings.ContainsAny(value, "\x00\r\n") {
		return nil, errors.New("代理地址无效")
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, errors.New("代理端口无效")
		}
	}
	parsed.Scheme = scheme
	return parsed, nil
}

// ConfigureHTTP 按 Connection 的代理类型设置传输层。直连时显式清空 Proxy，
// 确保不受环境变量影响；仅支持 http/https/socks5 代理方案。
func (c *Connection) ConfigureHTTP(transport *http.Transport) error {
	if c == nil {
		c = DirectConnection()
	}
	transport.Proxy = nil
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = dialer.DialContext
	if c.HTTPProxy != nil {
		transport.Proxy = http.ProxyURL(c.HTTPProxy)
		return nil
	}
	if c.SOCKSProxy != nil {
		dialer, err := proxy.FromURL(c.SOCKSProxy, proxy.Direct)
		if err != nil {
			return errors.New("SOCKS5 代理配置无效")
		}
		contextDialer, ok := dialer.(proxy.ContextDialer)
		if !ok {
			return errors.New("SOCKS5 代理不支持取消")
		}
		transport.DialContext = contextDialer.DialContext
	}
	return nil
}

func (c *Connection) SOCKS5Dialer() (proxy.ContextDialer, error) {
	if c == nil || c.SOCKSProxy == nil {
		return nil, errors.New("BT 代理仅支持 SOCKS5")
	}
	dialer, err := proxy.FromURL(c.SOCKSProxy, proxy.Direct)
	if err != nil {
		return nil, errors.New("SOCKS5 代理配置无效")
	}
	contextDialer, ok := dialer.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("SOCKS5 代理不支持取消")
	}
	return contextDialer, nil
}

// UsesProxy 判断连接是否经过代理（HTTP 或 SOCKS5 任一存在）。
func (c *Connection) UsesProxy() bool {
	return c != nil && (c.HTTPProxy != nil || c.SOCKSProxy != nil)
}

// Close 幂等关闭连接持有的扩展资源（例如完整核心进程）；
// 直连连接没有资源时为空操作。
func (c *Connection) Close() error {
	if c == nil || c.close == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		if c.close != nil {
			c.closeErr = c.close()
		}
	})
	return c.closeErr
}

func connectionFingerprint(kind, value string) string {
	digest := sha256.Sum256([]byte(kind + "\n" + value))
	return hex.EncodeToString(digest[:])
}
