package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"gofile/internal/model"

	"github.com/jlaffaye/ftp"
	"github.com/pkg/sftp"
	"github.com/studio-b12/gowebdav"
	smb2 "gofile/internal/smb2"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Config 描述一个远程位置连接配置。Password、PrivateKey 等敏感字段在服务层
// 成功建立连接后会迁移到钥匙串，profiles.json 只保存不含秘密的副本；
// Address 不接受内嵌账号（尤其是 WebDAV）。
type Config struct {
	Protocol   string `json:"protocol"`
	Name       string `json:"name"`
	Address    string `json:"address"`
	Root       string `json:"root"`
	Share      string `json:"share"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	Domain     string `json:"domain"`
	PrivateKey string `json:"privateKey"`
	HostKey    string `json:"hostKey"`
	KnownHosts string `json:"knownHosts"`
}

type backend interface {
	List(string) ([]model.Entry, error)
	Open(string) (io.ReadCloser, error)
	Write(string, io.Reader) error
	Mkdir(string) error
	Delete(string, bool) error
	Rename(string, string) error
	Close() error
}

// Connection 表示一个已连接的远程位置。backend 的具体实现取决于协议，
// 其并发安全由底层客户端决定；Security 保存面向用户的安全状态说明。
type Connection struct {
	ID                string
	Name              string
	Protocol          string
	Root              string
	Security          string
	CredentialStorage string
	mu                sync.Mutex
	backend           backend
}

// Manager 管理远程连接：限制总数（默认上限由启动参数给出）、提供连接 ID、
// 记录连接状态与凭据存储位置。mu 保护连接表与连接对象中可变的 CredentialStorage。
type Manager struct {
	mu             sync.RWMutex
	connections    map[string]*Connection
	maxConnections int
}

var ErrTooManyConnections = errors.New("远程位置数量已达上限")

func NewManager() *Manager { return NewManagerWithLimit(32) }

func NewManagerWithLimit(limit int) *Manager {
	if limit <= 0 {
		limit = 32
	}
	return &Manager{connections: make(map[string]*Connection), maxConnections: limit}
}

// Connect 生成随机连接 ID 后建立远程连接。
func (m *Manager) Connect(ctx context.Context, config Config) (model.RemoteInfo, error) {
	return m.ConnectWithID(ctx, config, "")
}

// ConnectWithID 建立并测试远程连接，identifier 为空时生成随机 ID。
//
// 流程：规范协议名、检查连接数上限、补全默认远程根目录与默认端口，
// 选择协议后端并执行一次根目录 List 验证可用性；成功后在管理器锁内做
// 第二次容量检查并登记连接，失败时关闭已创建的后端。密码/私钥不进入返回的
// model.RemoteInfo，只通过 CredentialStorage 标记实际存储位置。
func (m *Manager) ConnectWithID(ctx context.Context, config Config, identifier string) (model.RemoteInfo, error) {
	config.Protocol = strings.ToLower(strings.TrimSpace(config.Protocol))
	if config.Address == "" {
		return model.RemoteInfo{}, errors.New("服务器地址不能为空")
	}
	m.mu.RLock()
	full := len(m.connections) >= m.maxConnections
	m.mu.RUnlock()
	if full {
		return model.RemoteInfo{}, ErrTooManyConnections
	}
	if config.Root == "" {
		config.Root = defaultRoot(config.Protocol)
	}
	var (
		b   backend
		err error
	)
	switch config.Protocol {
	case "webdav":
		b, err = newWebDAV(config)
	case "smb":
		b, err = newSMB(ctx, config)
	case "ftp":
		b, err = newFTP(ctx, config)
	case "sftp":
		b, err = newSFTP(ctx, config)
	default:
		return model.RemoteInfo{}, errors.New("不支持的协议")
	}
	if err != nil {
		return model.RemoteInfo{}, err
	}
	if _, err := b.List(config.Root); err != nil {
		b.Close()
		return model.RemoteInfo{}, fmt.Errorf("连接测试失败: %w", err)
	}
	if identifier == "" {
		idBytes := make([]byte, 10)
		if _, err := rand.Read(idBytes); err != nil {
			b.Close()
			return model.RemoteInfo{}, err
		}
		identifier = hex.EncodeToString(idBytes)
	}
	if len(identifier) > 128 {
		b.Close()
		return model.RemoteInfo{}, errors.New("远程位置标识无效")
	}
	name := strings.TrimSpace(config.Name)
	if name == "" {
		name = config.Protocol + " · " + config.Address
	}
	c := &Connection{ID: identifier, Name: name, Protocol: config.Protocol, Root: config.Root, Security: protocolSecurity(config), CredentialStorage: "memory", backend: b}
	m.mu.Lock()
	if len(m.connections) >= m.maxConnections {
		m.mu.Unlock()
		b.Close()
		return model.RemoteInfo{}, ErrTooManyConnections
	}
	if _, exists := m.connections[c.ID]; exists {
		m.mu.Unlock()
		b.Close()
		return model.RemoteInfo{}, errors.New("远程位置标识已存在")
	}
	m.connections[c.ID] = c
	m.mu.Unlock()
	return info(c), nil
}

func (m *Manager) List() []model.RemoteInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]model.RemoteInfo, 0, len(m.connections))
	for _, c := range m.connections {
		out = append(out, info(c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *Manager) Disconnect(id string) error {
	m.mu.Lock()
	c, ok := m.connections[id]
	delete(m.connections, id)
	m.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	return c.Close()
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, c := range m.connections {
		c.Close()
		delete(m.connections, id)
	}
}

func (m *Manager) Get(id string) (*Connection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.connections[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	return c, nil
}

// SetCredentialStorage 在管理器锁保护下更新连接信息的凭据存储位置，
// 避免与 List 并发读取 CredentialStorage 产生数据竞争。
func (m *Manager) SetCredentialStorage(id, storage string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.connections[id]; ok {
		c.CredentialStorage = storage
	}
}

func info(c *Connection) model.RemoteInfo {
	return model.RemoteInfo{ID: c.ID, Name: c.Name, Protocol: c.Protocol, Root: c.Root, Security: c.Security, Capabilities: []string{"list", "read", "write", "mkdir", "rename", "delete"}, Connected: true, CredentialStorage: c.CredentialStorage}
}

func ProfileInfo(config Config, identifier string, storage string) model.RemoteInfo {
	name := strings.TrimSpace(config.Name)
	if name == "" {
		name = config.Protocol + " · " + config.Address
	}
	return model.RemoteInfo{ID: identifier, Name: name, Protocol: config.Protocol, Root: config.Root, Security: protocolSecurity(config), Capabilities: []string{"list", "read", "write", "mkdir", "rename", "delete"}, Connected: false, CredentialStorage: storage}
}

func protocolSecurity(config Config) string {
	switch config.Protocol {
	case "webdav":
		if strings.HasPrefix(strings.ToLower(config.Address), "http://") {
			return "WebDAV 使用明文 HTTP，凭据与文件内容可能被网络窃听"
		}
		return "WebDAV 使用 HTTPS 加密会话"
	case "smb":
		return "SMB 传输加密取决于服务端配置"
	case "ftp":
		return "FTP 使用明文连接，凭据与文件内容可能被网络窃听"
	case "sftp":
		return "SFTP 使用经过主机密钥验证的 SSH 加密会话"
	default:
		return "远程连接"
	}
}

// resolve 把外部传入的相对路径规范化为远端根内路径：
// 拒绝 NUL、绝对路径与 ".." 段，统一反斜杠并折叠 "." 与重复分隔符。
func (c *Connection) resolve(rel string) (string, error) {
	if strings.ContainsRune(rel, '\x00') || strings.HasPrefix(rel, "/") {
		return "", errors.New("远程路径无效")
	}
	normalized := strings.ReplaceAll(rel, "\\", "/")
	for _, part := range strings.Split(normalized, "/") {
		if part == ".." {
			return "", errors.New("远程路径无效")
		}
	}
	clean := strings.TrimPrefix(path.Clean("/"+normalized), "/")
	return path.Join(c.Root, clean), nil
}

func (c *Connection) relative(name string) string {
	root := strings.TrimSuffix(c.Root, "/")
	if name == root || name == "." {
		return ""
	}
	return strings.TrimPrefix(strings.TrimPrefix(name, root), "/")
}

func (c *Connection) List(rel string) ([]model.Entry, error) {
	name, err := c.resolve(rel)
	if err != nil {
		return nil, err
	}
	// 同一连接上的底层协议客户端（尤其 FTP）不保证并发安全，
	// 因此所有操作都在连接级互斥锁下串行执行。
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, err := c.backend.List(name)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		entries[i].Path = c.relative(entries[i].Path)
	}
	return entries, nil
}

func (c *Connection) Open(rel string) (io.ReadCloser, error) {
	name, err := c.resolve(rel)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	reader, err := c.backend.Open(name)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	// 读取流期间保持连接锁，直到调用方 Close；这样不会出现同一 FTP/SMB 会话
	// 同时读写的竞态。调用方必须关闭返回的 reader。
	return &lockedReadCloser{ReadCloser: reader, unlock: c.mu.Unlock}, nil
}

func (c *Connection) Write(rel string, r io.Reader) error {
	name, err := c.resolve(rel)
	if err != nil {
		return err
	}
	if path.Clean(name) == path.Clean(c.Root) {
		return errors.New("远程管理根目录不能作为文件写入")
	}
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	temporary := path.Join(path.Dir(name), ".gofile-upload-"+hex.EncodeToString(id))
	if err := c.backend.Write(temporary, r); err != nil {
		_ = c.backend.Delete(temporary, false)
		return err
	}
	if err := c.backend.Rename(temporary, name); err != nil {
		_ = c.backend.Delete(temporary, false)
		return err
	}
	return nil
}

func (c *Connection) Mkdir(rel string) error {
	name, err := c.resolve(rel)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.backend.Mkdir(name)
}

func (c *Connection) Delete(rel string, directory bool) error {
	normalized := strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	if normalized == "" || normalized == "." || normalized == "/" || strings.TrimSuffix(normalized, "/") == "" {
		return errors.New("不能删除远程管理根目录")
	}
	name, err := c.resolve(rel)
	if err != nil {
		return err
	}
	if path.Clean(name) == path.Clean(c.Root) {
		return errors.New("不能删除远程管理根目录")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.backend.Delete(name, directory)
}

func (c *Connection) Rename(from, to string) error {
	oldName, err := c.resolve(from)
	if err != nil {
		return err
	}
	newName, err := c.resolve(to)
	if err != nil {
		return err
	}
	if path.Clean(oldName) == path.Clean(c.Root) || path.Clean(newName) == path.Clean(c.Root) {
		return errors.New("不能重命名远程管理根目录")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.backend.Rename(oldName, newName)
}

// Close 在连接锁保护下关闭协议客户端，避免与进行中的操作并发冲突。
func (c *Connection) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.backend.Close()
}

// lockedReadCloser 把连接锁的生命周期绑定到读取流上：
// Close 关闭底层 reader 后释放连接锁，重复 Close 只释放一次。
type lockedReadCloser struct {
	io.ReadCloser
	once   sync.Once
	unlock func()
}

func (r *lockedReadCloser) Close() error {
	err := r.ReadCloser.Close()
	r.once.Do(r.unlock)
	return err
}

func defaultRoot(protocol string) string {
	if protocol == "smb" {
		return "."
	}
	return "/"
}

func entry(name, fullPath string, info os.FileInfo) model.Entry {
	return model.Entry{Name: name, Path: fullPath, Directory: info.IsDir(), Size: info.Size(), ModTime: info.ModTime(), MIME: mimeFor(name, info.IsDir())}
}

func mimeFor(name string, directory bool) string {
	if directory {
		return "inode/directory"
	}
	ext := strings.ToLower(path.Ext(name))
	types := map[string]string{".txt": "text/plain", ".md": "text/markdown", ".json": "application/json", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".svg": "image/svg+xml", ".mp3": "audio/mpeg", ".wav": "audio/wav", ".mp4": "video/mp4", ".webm": "video/webm", ".pdf": "application/pdf"}
	if value := types[ext]; value != "" {
		return value
	}
	return "application/octet-stream"
}

type webdavBackend struct{ client *gowebdav.Client }

func newWebDAV(config Config) (backend, error) {
	if !strings.HasPrefix(config.Address, "https://") && !strings.HasPrefix(config.Address, "http://") {
		config.Address = "https://" + config.Address
	}
	// 地址中的内嵌账号会被原样写入 profiles.json（密码只在独立密钥中清除），
	// 因此明确拒绝 user:pass@host 形式，要求账号通过独立字段填写。
	parsed, err := url.Parse(config.Address)
	if err != nil || parsed.Host == "" {
		return nil, errors.New("WebDAV 地址无效")
	}
	if parsed.User != nil {
		return nil, errors.New("WebDAV 地址不能包含内嵌账号，请使用用户名和密码字段")
	}
	client := gowebdav.NewClient(config.Address, config.Username, config.Password)
	client.SetTimeout(30 * time.Second)
	if err := client.Connect(); err != nil {
		return nil, err
	}
	return &webdavBackend{client: client}, nil
}

func (b *webdavBackend) List(name string) ([]model.Entry, error) {
	items, err := b.client.ReadDir(name)
	if err != nil {
		return nil, err
	}
	out := make([]model.Entry, 0, len(items))
	for _, item := range items {
		full := path.Join(name, item.Name())
		out = append(out, entry(item.Name(), full, item))
	}
	sortEntries(out)
	return out, nil
}
func (b *webdavBackend) Open(name string) (io.ReadCloser, error) { return b.client.ReadStream(name) }
func (b *webdavBackend) Write(name string, r io.Reader) error {
	return b.client.WriteStream(name, r, 0o644)
}
func (b *webdavBackend) Mkdir(name string) error          { return b.client.Mkdir(name, 0o755) }
func (b *webdavBackend) Delete(name string, _ bool) error { return b.client.Remove(name) }
func (b *webdavBackend) Rename(oldName, newName string) error {
	return b.client.Rename(oldName, newName, false)
}
func (b *webdavBackend) Close() error { return nil }

type smbBackend struct {
	conn    net.Conn
	session *smb2.Session
	share   *smb2.Share
}

func newSMB(ctx context.Context, config Config) (backend, error) {
	if !strings.Contains(config.Address, ":") {
		config.Address += ":445"
	}
	if config.Share == "" {
		return nil, errors.New("SMB 共享名不能为空")
	}
	conn, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", config.Address)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	stopCancellation := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	dialer := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: config.Username, Password: config.Password, Domain: config.Domain}}
	session, err := dialer.Dial(conn)
	if err != nil {
		stopCancellation()
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	share, err := session.Mount(config.Share)
	if err != nil {
		stopCancellation()
		session.Logoff()
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if !stopCancellation() && ctx.Err() != nil {
		share.Umount()
		session.Logoff()
		conn.Close()
		return nil, ctx.Err()
	}
	_ = conn.SetDeadline(time.Time{})
	return &smbBackend{conn: conn, session: session, share: share}, nil
}

func (b *smbBackend) List(name string) ([]model.Entry, error) {
	items, err := b.share.ReadDir(name)
	if err != nil {
		return nil, err
	}
	out := make([]model.Entry, 0, len(items))
	for _, item := range items {
		full := path.Join(name, item.Name())
		out = append(out, entry(item.Name(), full, item))
	}
	sortEntries(out)
	return out, nil
}
func (b *smbBackend) Open(name string) (io.ReadCloser, error) { return b.share.Open(name) }
func (b *smbBackend) Write(name string, r io.Reader) error {
	f, err := b.share.Create(name)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
func (b *smbBackend) Mkdir(name string) error { return b.share.Mkdir(name, 0o755) }
func (b *smbBackend) Delete(name string, directory bool) error {
	if directory {
		return b.share.RemoveAll(name)
	}
	return b.share.Remove(name)
}
func (b *smbBackend) Rename(oldName, newName string) error { return b.share.Rename(oldName, newName) }
func (b *smbBackend) Close() error {
	if b.share != nil {
		b.share.Umount()
	}
	if b.session != nil {
		b.session.Logoff()
	}
	if b.conn != nil {
		return b.conn.Close()
	}
	return nil
}

type ftpBackend struct{ client *ftp.ServerConn }

func newFTP(ctx context.Context, config Config) (backend, error) {
	if !strings.Contains(config.Address, ":") {
		config.Address += ":21"
	}
	client, err := ftp.Dial(config.Address, ftp.DialWithTimeout(20*time.Second), ftp.DialWithContext(ctx))
	if err != nil {
		return nil, err
	}
	if err := client.Login(config.Username, config.Password); err != nil {
		client.Quit()
		return nil, err
	}
	return &ftpBackend{client: client}, nil
}

func (b *ftpBackend) List(name string) ([]model.Entry, error) {
	items, err := b.client.List(name)
	if err != nil {
		return nil, err
	}
	out := make([]model.Entry, 0, len(items))
	for _, item := range items {
		if item.Name == "." || item.Name == ".." {
			continue
		}
		full := path.Join(name, item.Name)
		out = append(out, model.Entry{Name: item.Name, Path: full, Directory: item.Type == ftp.EntryTypeFolder, Size: int64(item.Size), ModTime: item.Time, MIME: mimeFor(item.Name, item.Type == ftp.EntryTypeFolder)})
	}
	sortEntries(out)
	return out, nil
}
func (b *ftpBackend) Open(name string) (io.ReadCloser, error) { return b.client.Retr(name) }
func (b *ftpBackend) Write(name string, r io.Reader) error    { return b.client.Stor(name, r) }
func (b *ftpBackend) Mkdir(name string) error                 { return b.client.MakeDir(name) }
func (b *ftpBackend) Delete(name string, directory bool) error {
	if directory {
		return b.client.RemoveDirRecur(name)
	}
	return b.client.Delete(name)
}
func (b *ftpBackend) Rename(oldName, newName string) error { return b.client.Rename(oldName, newName) }
func (b *ftpBackend) Close() error                         { return b.client.Quit() }

type sftpBackend struct {
	sshClient *ssh.Client
	client    *sftp.Client
}

func newSFTP(ctx context.Context, config Config) (backend, error) {
	if !strings.Contains(config.Address, ":") {
		config.Address += ":22"
	}
	auth := make([]ssh.AuthMethod, 0, 2)
	if config.Password != "" {
		auth = append(auth, ssh.Password(config.Password))
	}
	if config.PrivateKey != "" {
		var signer ssh.Signer
		var err error
		if config.Password != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(config.PrivateKey), []byte(config.Password))
			if err != nil {
				signer, err = ssh.ParsePrivateKey([]byte(config.PrivateKey))
			}
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(config.PrivateKey))
		}
		if err != nil {
			return nil, fmt.Errorf("解析 SFTP 私钥失败: %w", err)
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	callback, err := hostKeyCallback(config)
	if err != nil {
		return nil, err
	}
	sshConfig := &ssh.ClientConfig{User: config.Username, Auth: auth, HostKeyCallback: callback, Timeout: 20 * time.Second}
	conn, err := (&net.Dialer{Timeout: 20 * time.Second}).DialContext(ctx, "tcp", config.Address)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	stopCancellation := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	sshConn, channels, requests, err := ssh.NewClientConn(conn, config.Address, sshConfig)
	if err != nil {
		stopCancellation()
		conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	sshClient := ssh.NewClient(sshConn, channels, requests)
	client, err := sftp.NewClient(sshClient)
	if err != nil {
		stopCancellation()
		sshClient.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if !stopCancellation() && ctx.Err() != nil {
		client.Close()
		sshClient.Close()
		return nil, ctx.Err()
	}
	_ = conn.SetDeadline(time.Time{})
	return &sftpBackend{sshClient: sshClient, client: client}, nil
}

func hostKeyCallback(config Config) (ssh.HostKeyCallback, error) {
	if config.HostKey != "" {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(config.HostKey)))
		if err != nil {
			return nil, fmt.Errorf("服务器主机公钥无效: %w", err)
		}
		return func(_ string, _ net.Addr, remote ssh.PublicKey) error {
			if !bytes.Equal(key.Marshal(), remote.Marshal()) {
				return errors.New("SFTP 主机密钥不匹配")
			}
			return nil
		}, nil
	}
	name := config.KnownHosts
	if name == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		name = path.Join(home, ".ssh", "known_hosts")
	}
	if _, err := os.Stat(name); err != nil {
		return nil, fmt.Errorf("SFTP 需要 known_hosts 或主机公钥: %w", err)
	}
	return knownhosts.New(name)
}

func (b *sftpBackend) List(name string) ([]model.Entry, error) {
	items, err := b.client.ReadDir(name)
	if err != nil {
		return nil, err
	}
	out := make([]model.Entry, 0, len(items))
	for _, item := range items {
		full := path.Join(name, item.Name())
		out = append(out, entry(item.Name(), full, item))
	}
	sortEntries(out)
	return out, nil
}
func (b *sftpBackend) Open(name string) (io.ReadCloser, error) { return b.client.Open(name) }
func (b *sftpBackend) Write(name string, r io.Reader) error {
	f, err := b.client.Create(name)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}
func (b *sftpBackend) Mkdir(name string) error { return b.client.Mkdir(name) }
func (b *sftpBackend) Delete(name string, directory bool) error {
	if directory {
		return b.client.RemoveAll(name)
	}
	return b.client.Remove(name)
}
func (b *sftpBackend) Rename(oldName, newName string) error { return b.client.Rename(oldName, newName) }
func (b *sftpBackend) Close() error {
	if b.client != nil {
		b.client.Close()
	}
	if b.sshClient != nil {
		return b.sshClient.Close()
	}
	return nil
}

func sortEntries(entries []model.Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Directory != entries[j].Directory {
			return entries[i].Directory
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}
