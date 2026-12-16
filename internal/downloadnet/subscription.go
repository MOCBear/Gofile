package downloadnet

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"gofile/internal/profiles"

	"gopkg.in/yaml.v3"
)

const (
	maxSubscriptionBytes = 4 << 20
	maxKeyringBytes      = 1 << 20
	maxSubscriptionNodes = 256
	maxSubscriptions     = 16
)

type Node struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Type         string         `json:"type"`
	Supported    bool           `json:"supported"`
	RequiresCore bool           `json:"requiresCore"`
	Reason       string         `json:"reason,omitempty"`
	ProxyURL     string         `json:"-"`
	Raw          map[string]any `json:"-"`
}

type Subscription struct {
	ID                string `json:"id"`
	Nodes             []Node `json:"nodes"`
	CredentialStorage string `json:"credentialStorage"`
}

type SecretStore interface {
	Put(string, string) (string, string, error)
	Get(string) (string, error)
	Delete(string) error
}

type ProfileStore interface {
	Add(profiles.Record) error
	List(string) []profiles.Record
}

type storedSubscription struct {
	nodes     map[string]Node
	secretRef string
	raw       []byte
}

// Manager 保存订阅节点并负责把 Selection 解析为可用的代理连接。
//
// 订阅原文可能保存在钥匙串（通过 SecretRef 间接引用），也可能只存在内存；
// 配置文件中只保存清洗后的节点元数据（不含代理凭据）。Manager 的
// subscriptions 与配置字段由 mu 保护；ConfigureSecrets/ConfigureCore
// 可在启动早期重新配置依赖。
type Manager struct {
	mu            sync.RWMutex
	subscriptions map[string]storedSubscription
	core          Core
	coreEnabled   func() bool
	secrets       SecretStore
	profiles      ProfileStore
}

func NewManager() *Manager {
	return &Manager{subscriptions: make(map[string]storedSubscription), coreEnabled: func() bool { return false }}
}

// ConfigureSecrets 注入凭据与配置存储，并从已保存的订阅记录恢复节点表。
// 恢复时只校验记录 ID 与 Config 中的 ID 一致；节点原文若在钥匙串中，
// 会在实际连接时按需读取并解析。
func (m *Manager) ConfigureSecrets(store SecretStore, profileStore ProfileStore) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.secrets = store
	m.profiles = profileStore
	if store == nil || profileStore == nil {
		return
	}
	for _, record := range profileStore.List("subscription") {
		var subscription Subscription
		if err := json.Unmarshal(record.Config, &subscription); err != nil || subscription.ID != record.ID {
			continue
		}
		stored := storedSubscription{nodes: make(map[string]Node, len(subscription.Nodes)), secretRef: record.SecretRef}
		for _, node := range subscription.Nodes {
			stored.nodes[node.ID] = node
		}
		m.subscriptions[record.ID] = stored
	}
}

// Remove 从内存节点表移除订阅。调用方（服务层）负责同时清理 profiles 记录与钥匙串条目。
func (m *Manager) Remove(identifier string) {
	m.mu.Lock()
	delete(m.subscriptions, identifier)
	m.mu.Unlock()
}

// List 返回按 ID 排序的订阅快照，并对其中的节点按名称排序；
// 不返回代理 URL/原始配置等敏感字段。
func (m *Manager) List() []Subscription {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]Subscription, 0, len(m.subscriptions))
	for identifier, stored := range m.subscriptions {
		storage := "memory"
		if stored.secretRef != "" {
			storage = "keyring"
		}
		nodes := make([]Node, 0, len(stored.nodes))
		for _, node := range stored.nodes {
			nodes = append(nodes, node)
		}
		result = append(result, Subscription{ID: identifier, Nodes: nodes, CredentialStorage: storage})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	for _, subscription := range result {
		sort.Slice(subscription.Nodes, func(i, j int) bool { return subscription.Nodes[i].Name < subscription.Nodes[j].Name })
	}
	return result
}

func (m *Manager) ConfigureCore(core Core, enabled func() bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.core = core
	if enabled != nil {
		m.coreEnabled = enabled
	}
}

// Import 拉取并解析订阅地址，保存节点后返回订阅摘要。
//
// 安全与限制：地址仅支持 http/https 且不能内嵌账号；请求不经过环境代理，
// 限制重定向次数、响应头大小与 4 MiB 响应体；解析结果必须至少有一个节点。
// 订阅数上限 16；原文不超过 1 MiB 且钥匙串可用时把原文写入钥匙串，
// 配置文件仅保存清洗后的节点；否则原文只保存在当前进程内存。
func (m *Manager) Import(ctx context.Context, address string) (Subscription, error) {
	if len(address) > 8192 || strings.TrimSpace(address) != address {
		return Subscription{}, errors.New("订阅地址无效")
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.Scheme != "https" && parsed.Scheme != "http" || parsed.User != nil {
		return Subscription{}, errors.New("订阅地址仅支持 HTTP 或 HTTPS，且不能包含内嵌账号")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return Subscription{}, errors.New("订阅地址无效")
	}
	request.Header.Set("User-Agent", "GoFile/1.0")
	request.Header.Set("Accept-Encoding", "identity")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ResponseHeaderTimeout = 30 * time.Second
	transport.MaxResponseHeaderBytes = 32 << 10
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("订阅重定向次数过多")
		}
		if request.URL.Scheme != "https" && request.URL.Scheme != "http" || request.URL.Host == "" || request.URL.User != nil {
			return errors.New("订阅重定向地址无效")
		}
		return nil
	}}
	requestContext, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request = request.WithContext(requestContext)
	response, err := client.Do(request)
	if err != nil {
		return Subscription{}, errors.New("无法获取订阅内容")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Subscription{}, fmt.Errorf("订阅服务器返回 HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxSubscriptionBytes+1))
	if err != nil {
		return Subscription{}, errors.New("读取订阅内容失败")
	}
	if len(data) > maxSubscriptionBytes {
		return Subscription{}, errors.New("订阅内容超过 4 MiB 限制")
	}
	nodes, err := parseSubscription(data)
	if err != nil {
		return Subscription{}, err
	}
	if len(nodes) == 0 {
		return Subscription{}, errors.New("订阅不包含可用节点")
	}
	identifier, err := subscriptionID()
	if err != nil {
		return Subscription{}, err
	}
	m.mu.RLock()
	full := len(m.subscriptions) >= maxSubscriptions
	m.mu.RUnlock()
	if full {
		return Subscription{}, errors.New("最多保留 16 个订阅，请移除不再使用的订阅")
	}
	storage := "memory"
	var secretRef string
	storedNodes := nodes
	var raw []byte = data
	if m.secrets != nil && m.profiles != nil && len(data) <= maxKeyringBytes {
		reference, actualStorage, err := m.secrets.Put("subscription", string(data))
		if err == nil && actualStorage == "keyring" {
			storage = actualStorage
			secretRef = reference
			raw = nil
			storedNodes = scrubNodes(nodes)
			encoded, _ := json.Marshal(Subscription{ID: identifier, Nodes: storedNodes, CredentialStorage: storage})
			if err := m.profiles.Add(profiles.Record{Kind: "subscription", ID: identifier, SecretRef: secretRef, Config: encoded}); err != nil {
				_ = m.secrets.Delete(secretRef)
				storage = "memory"
				secretRef = ""
				raw = data
				storedNodes = nodes
			}
		}
	}
	stored := storedSubscription{nodes: make(map[string]Node, len(storedNodes)), secretRef: secretRef, raw: raw}
	for _, node := range storedNodes {
		stored.nodes[node.ID] = node
	}
	m.mu.Lock()
	m.subscriptions[identifier] = stored
	m.mu.Unlock()
	return Subscription{ID: identifier, Nodes: storedNodes, CredentialStorage: storage}, nil
}

// Connect 根据 Selection 构造网络连接：
//   - direct 返回直连连接；
//   - manual 从 ProxyURL 或 SecretRef 取出手动代理地址；
//   - subscription 查找订阅节点，优先从内存节点取，若记录带 SecretRef 则从钥匙串
//     重新读取并解析原文以获取最新代理凭据；需要完整核心的节点会调用 proxycore.Start
//     启动回环代理。连接失败不会回退为直连。
func (m *Manager) Connect(ctx context.Context, selection Selection) (*Connection, error) {
	if err := ValidateSelection(selection); err != nil {
		return nil, err
	}
	switch selection.Mode {
	case "", "direct":
		return DirectConnection(), nil
	case "manual":
		address := selection.ProxyURL
		if address == "" && selection.SecretRef != "" && m.secrets != nil {
			value, err := m.secrets.Get(selection.SecretRef)
			if err != nil {
				return nil, errors.New("无法从钥匙串读取代理凭据，请重新填写代理地址")
			}
			address = value
		}
		return directProxyConnection(address)
	}
	m.mu.RLock()
	stored, ok := m.subscriptions[selection.SubscriptionID]
	node, nodeOK := stored.nodes[selection.NodeID]
	core := m.core
	enabled := m.coreEnabled
	secretStore := m.secrets
	m.mu.RUnlock()
	if !ok || !nodeOK {
		return nil, errors.New("订阅或节点已失效，请重新导入")
	}
	if stored.secretRef != "" {
		if secretStore == nil {
			return nil, errors.New("订阅凭据存储不可用，请重新导入")
		}
		payload, err := secretStore.Get(stored.secretRef)
		if err != nil {
			return nil, errors.New("无法从钥匙串读取订阅，请重新导入")
		}
		nodes, err := parseSubscription([]byte(payload))
		if err != nil {
			return nil, errors.New("钥匙串中的订阅内容无效，请重新导入")
		}
		found := false
		for _, candidate := range nodes {
			if candidate.ID == selection.NodeID {
				node = candidate
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("订阅节点已变化，请重新导入")
		}
	}
	if !node.Supported {
		return nil, errors.New("该订阅节点不受支持: " + node.Reason)
	}
	if node.RequiresCore {
		if core == nil || enabled == nil || !enabled() {
			return nil, errors.New("该节点需要先在设置中启用完整订阅核心")
		}
		connection, err := core.Start(ctx, node)
		if err != nil {
			return nil, err
		}
		encoded, _ := json.Marshal(node.Raw)
		connection.Fingerprint = connectionFingerprint("subscription", string(encoded))
		connection.Label = "订阅节点 " + node.Name
		return connection, nil
	}
	connection, err := directProxyConnection(node.ProxyURL)
	if err != nil {
		return nil, err
	}
	connection.Label = "订阅节点 " + node.Name
	return connection, nil
}

func directProxyConnection(value string) (*Connection, error) {
	parsed, err := parseProxyURL(value, true)
	if err != nil {
		return nil, err
	}
	connection := &Connection{Fingerprint: connectionFingerprint("proxy", parsed.String()), Label: strings.ToUpper(parsed.Scheme) + " 代理"}
	if parsed.Scheme == "socks5" || parsed.Scheme == "socks5h" {
		connection.SOCKSProxy = parsed
	} else {
		connection.HTTPProxy = parsed
	}
	return connection, nil
}

// Close 关闭所有由完整核心进程产生的连接，释放子进程与临时目录。
func (m *Manager) Close() error {
	m.mu.Lock()
	subscriptions := m.subscriptions
	core := m.core
	m.subscriptions = make(map[string]storedSubscription)
	m.mu.Unlock()
	clear(subscriptions)
	if core != nil {
		return core.Close()
	}
	return nil
}

func subscriptionID() (string, error) {
	data := make([]byte, 12)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}

func scrubNodes(nodes []Node) []Node {
	result := make([]Node, len(nodes))
	for index, node := range nodes {
		node.Raw = nil
		node.ProxyURL = ""
		result[index] = node
	}
	return result
}

func parseSubscription(data []byte) ([]Node, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, errors.New("订阅内容为空")
	}
	var document struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &document); err == nil && document.Proxies != nil {
		return parseClashNodes(document.Proxies)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, trimmed))
	if err == nil {
		trimmed = string(decoded)
	}
	var nodes []Node
	seen := make(map[string]struct{})
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line == "" {
			continue
		}
		if len(nodes) >= maxSubscriptionNodes {
			return nil, errors.New("订阅节点超过 256 个限制")
		}
		parsed, parseErr := url.Parse(line)
		if parseErr != nil {
			return nil, errors.New("订阅列表包含无效节点地址")
		}
		name := parsed.Hostname()
		if name == "" {
			name = "未命名节点"
		}
		if _, exists := seen[name]; exists {
			return nil, errors.New("订阅包含重复节点名称")
		}
		seen[name] = struct{}{}
		node := Node{Name: name, Type: strings.ToLower(parsed.Scheme), Reason: "该 URI 类型需要 Clash/Mihomo YAML 节点配置"}
		if _, proxyErr := parseProxyURL(line, true); proxyErr == nil {
			node.Supported = true
			node.ProxyURL = line
			node.Reason = ""
		}
		encoded, _ := json.Marshal([]string{node.Name, node.Type, line})
		node.ID = connectionFingerprint("node", string(encoded))
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func parseClashNodes(rawNodes []map[string]any) ([]Node, error) {
	if len(rawNodes) > maxSubscriptionNodes {
		return nil, errors.New("订阅节点超过 256 个限制")
	}
	nodes := make([]Node, 0, len(rawNodes))
	seen := make(map[string]struct{}, len(rawNodes))
	for _, raw := range rawNodes {
		if err := validateNodeValue(raw, 0); err != nil {
			return nil, err
		}
		name, _ := raw["name"].(string)
		typeName, _ := raw["type"].(string)
		name = strings.TrimSpace(name)
		typeName = strings.ToLower(strings.TrimSpace(typeName))
		if name == "" || typeName == "" || len(name) > 256 || strings.ContainsAny(name, "\x00\r\n") {
			return nil, errors.New("订阅节点缺少有效名称或类型")
		}
		if _, ok := seen[name]; ok {
			return nil, errors.New("订阅包含重复节点名称")
		}
		seen[name] = struct{}{}
		node := Node{Name: name, Type: typeName, Raw: raw, RequiresCore: true, Supported: coreNodeSupported(typeName)}
		if typeName == "http" || typeName == "socks5" {
			proxyAddress, err := clashProxyURL(raw)
			if err != nil {
				node.Supported = false
				node.RequiresCore = false
				node.Reason = err.Error()
			} else {
				node.Supported = true
				node.RequiresCore = false
				node.ProxyURL = proxyAddress
			}
		} else if !node.Supported {
			node.Reason = "Mihomo 核心不支持该节点类型"
		}
		encoded, _ := json.Marshal(raw)
		node.ID = connectionFingerprint("node", string(encoded))
		nodes = append(nodes, node)
	}
	return nodes, nil
}

func clashProxyURL(raw map[string]any) (string, error) {
	typeName, _ := raw["type"].(string)
	server, _ := raw["server"].(string)
	port, ok := raw["port"].(int)
	if !ok || port < 1 || port > 65535 || strings.TrimSpace(server) != server || server == "" || strings.ContainsAny(server, "/\x00\r\n") {
		return "", errors.New("HTTP/SOCKS5 节点地址或端口无效")
	}
	scheme := strings.ToLower(typeName)
	if scheme == "http" {
		if tlsEnabled, _ := raw["tls"].(bool); tlsEnabled {
			scheme = "https"
		}
		if skipVerify, _ := raw["skip-cert-verify"].(bool); skipVerify {
			return "", errors.New("不允许跳过 HTTPS 代理证书校验")
		}
	} else if tlsEnabled, _ := raw["tls"].(bool); tlsEnabled {
		return "", errors.New("轻量模式不支持 TLS 上的 SOCKS5，请改用完整核心")
	}
	parsed := &url.URL{Scheme: scheme, Host: net.JoinHostPort(server, strconv.Itoa(port))}
	username, _ := raw["username"].(string)
	password, _ := raw["password"].(string)
	if username != "" || password != "" {
		parsed.User = url.UserPassword(username, password)
	}
	validated, err := parseProxyURL(parsed.String(), true)
	if err != nil {
		return "", err
	}
	return validated.String(), nil
}

func coreNodeSupported(typeName string) bool {
	switch typeName {
	case "ss", "ssr", "vmess", "vless", "trojan", "hysteria", "hysteria2", "hy2", "tuic", "wireguard", "anytls", "snell", "ssh", "mieru":
		return true
	default:
		return false
	}
}

func validateNodeValue(value any, depth int) error {
	if depth > 12 {
		return errors.New("订阅节点配置层级过深")
	}
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) > 128 {
			return errors.New("订阅节点字段过多")
		}
		for key, item := range typed {
			if len(key) > 128 {
				return errors.New("订阅节点字段名过长")
			}
			if err := validateNodeValue(item, depth+1); err != nil {
				return err
			}
		}
	case []any:
		if len(typed) > 256 {
			return errors.New("订阅节点数组过长")
		}
		for _, item := range typed {
			if err := validateNodeValue(item, depth+1); err != nil {
				return err
			}
		}
	case string:
		if len(typed) > 64<<10 {
			return errors.New("订阅节点字段值过长")
		}
	}
	return nil
}
