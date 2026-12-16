package mysqlstore

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"gofile/internal/model"

	"github.com/go-sql-driver/mysql"
)

// Config 描述一次 MySQL 连接参数。Password 与 CACert 仅供服务层建立连接/保存
// 到钥匙串使用，不能作为非敏感配置原样写入 profiles.json。
// TLSMode 为空或 "required" 时要求验证证书与主机名（可附加自定义 CA），
// "disabled" 才允许明文 TCP。
type Config struct {
	Name     string `json:"name"`
	Address  string `json:"address"`
	Username string `json:"username"`
	Password string `json:"password"`
	Database string `json:"database"`
	TLSMode  string `json:"tlsMode"`
	CACert   string `json:"caCert"`
}

// Connection 表示一个已连接的 MySQL 位置。db 由 database/sql 连接池管理；
// tlsName 是注册到 mysql 驱动的临时 TLS 配置名，关闭连接时注销。
// CredentialStorage 在并发读取时应通过 Manager.SetCredentialStorage 更新。
type Connection struct {
	ID                string
	Name              string
	Database          string
	Security          string
	CredentialStorage string
	db                *sql.DB
	tlsName           string
}

// Manager 管理多个 MySQL 连接及功能开关（启用/写入/分析）和连接数上限。
// 所有连接表与开关字段由 mu 保护；Configure 会在禁用或超限时关闭多余连接。
type Manager struct {
	mu             sync.RWMutex
	connections    map[string]*Connection
	maxConnections int
	enabled        bool
	writes         bool
	analysis       bool
}

// NewManager 创建默认启用的连接管理器，limit<=0 时上限为 4。
func NewManager(limit int) *Manager {
	if limit <= 0 {
		limit = 4
	}
	return &Manager{connections: make(map[string]*Connection), maxConnections: limit, enabled: true, writes: true, analysis: true}
}

// Configure 更新功能开关与连接数上限。禁用功能或现有连接数超过新上限时，
// 关闭全部现有连接并清空连接表（后续请求需要重新连接）。
func (m *Manager) Configure(enabled, writes, analysis bool, limit int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 4
	}
	m.enabled = enabled
	m.writes = writes
	m.analysis = analysis
	m.maxConnections = limit
	if !enabled || len(m.connections) > limit {
		for id, connection := range m.connections {
			connection.close()
			delete(m.connections, id)
		}
	}
}

// Enabled 返回当前启用、写入与分析的开关状态。
func (m *Manager) Enabled() (bool, bool, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.enabled, m.writes, m.analysis
}

// Connect 生成随机连接 ID 后连接 MySQL。
func (m *Manager) Connect(ctx context.Context, config Config) (model.RemoteInfo, error) {
	return m.ConnectWithID(ctx, config, "")
}

// ConnectWithID 连接 MySQL，并在 identifier 为空时生成随机 ID。
//
// 关键步骤：
//   - 校验参数长度、地址格式与 TLS 模式；TCP 默认验证证书与主机名，
//     自定义 CA 会注册独立的 TLS 配置；
//   - 通过 mysql.NewConnector 建立不拼接 SQL 的连接池（ParseTime、超时、
//     禁止多语句、开启 ClientFoundRows 以便按主键更新时按匹配行数判断）；
//   - Ping 成功后再做连接数上限检查，失败时关闭 db 并注销 TLS 配置；
//   - 连接后查询 Ssl_cipher 记录实际 TLS 状态，供界面显示安全提示。
func (m *Manager) ConnectWithID(ctx context.Context, config Config, identifier string) (model.RemoteInfo, error) {
	if enabled, _, _ := m.Enabled(); !enabled {
		return model.RemoteInfo{}, errors.New("MySQL 管理功能已在设置中禁用")
	}
	if strings.TrimSpace(config.Address) == "" {
		return model.RemoteInfo{}, errors.New("MySQL 地址不能为空")
	}
	if len(config.Address) > 4096 || len(config.Username) > 256 || len(config.Password) > 4096 || len(config.Database) > 64 || len(config.CACert) > 65536 {
		return model.RemoteInfo{}, errors.New("MySQL 连接参数过长")
	}
	m.mu.RLock()
	full := len(m.connections) >= m.maxConnections
	m.mu.RUnlock()
	if full {
		return model.RemoteInfo{}, errors.New("MySQL 连接数量已达上限")
	}
	connectorConfig := mysql.NewConfig()
	connectorConfig.User = config.Username
	connectorConfig.Passwd = config.Password
	connectorConfig.DBName = config.Database
	connectorConfig.ParseTime = true
	connectorConfig.Timeout = 10 * time.Second
	connectorConfig.ReadTimeout = 30 * time.Second
	connectorConfig.WriteTimeout = 30 * time.Second
	connectorConfig.MultiStatements = false
	// 行编辑以完整主键为条件，应把“匹配到 1 行”视为成功。
	// 默认驱动返回的是实际变更行数，保存未修改的值会得到 0 并被误判为失败。
	connectorConfig.ClientFoundRows = true
	connectorConfig.Loc = time.Local
	security := "MySQL 使用明文 TCP，凭据与数据可能被网络窃听"
	tlsName := ""
	if strings.HasPrefix(config.Address, "unix://") {
		connectorConfig.Net = "unix"
		connectorConfig.Addr = strings.TrimPrefix(config.Address, "unix://")
		security = "本机 MySQL Unix socket"
	} else {
		address := config.Address
		if !strings.Contains(address, ":") {
			address += ":3306"
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return model.RemoteInfo{}, errors.New("MySQL 地址格式无效")
		}
		connectorConfig.Net = "tcp"
		connectorConfig.Addr = address
		switch config.TLSMode {
		case "", "required":
			connectorConfig.TLSConfig = "true"
			security = "MySQL 使用验证证书与主机名的 TLS"
			if config.CACert != "" {
				pool := x509.NewCertPool()
				if !pool.AppendCertsFromPEM([]byte(config.CACert)) {
					return model.RemoteInfo{}, errors.New("MySQL CA 证书无效")
				}
				tlsName, err = registerTLS(pool, host)
				if err != nil {
					return model.RemoteInfo{}, err
				}
				connectorConfig.TLSConfig = tlsName
			}
		case "disabled":
			connectorConfig.TLSConfig = "false"
		default:
			return model.RemoteInfo{}, errors.New("MySQL TLS 模式无效")
		}
	}
	connector, err := mysql.NewConnector(connectorConfig)
	if err != nil {
		if tlsName != "" {
			mysql.DeregisterTLSConfig(tlsName)
		}
		return model.RemoteInfo{}, errors.New("MySQL 连接配置无效")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		if tlsName != "" {
			mysql.DeregisterTLSConfig(tlsName)
		}
		return model.RemoteInfo{}, PublicError(err)
	}
	if identifier == "" {
		identifier, err = randomID()
		if err != nil {
			db.Close()
			if tlsName != "" {
				mysql.DeregisterTLSConfig(tlsName)
			}
			return model.RemoteInfo{}, err
		}
	}
	if len(identifier) > 128 {
		db.Close()
		if tlsName != "" {
			mysql.DeregisterTLSConfig(tlsName)
		}
		return model.RemoteInfo{}, errors.New("MySQL 连接标识无效")
	}
	name := strings.TrimSpace(config.Name)
	if name == "" {
		name = "MySQL · " + config.Address
	}
	connection := &Connection{ID: identifier, Name: name, Database: config.Database, Security: security, CredentialStorage: "memory", db: db, tlsName: tlsName}
	if connectorConfig.Net == "tcp" && connectorConfig.TLSConfig != "false" {
		var variable, cipher string
		if err := db.QueryRowContext(ctx, "SHOW STATUS LIKE 'Ssl_cipher'").Scan(&variable, &cipher); err == nil && cipher == "" {
			connection.Security = "MySQL 连接未协商 TLS，当前为明文"
		}
	}
	m.mu.Lock()
	if len(m.connections) >= m.maxConnections {
		m.mu.Unlock()
		connection.close()
		return model.RemoteInfo{}, errors.New("MySQL 连接数量已达上限")
	}
	if _, exists := m.connections[identifier]; exists {
		m.mu.Unlock()
		connection.close()
		return model.RemoteInfo{}, errors.New("MySQL 连接标识已存在")
	}
	m.connections[identifier] = connection
	m.mu.Unlock()
	return connectionInfo(connection), nil
}

func registerTLS(pool *x509.CertPool, host string) (string, error) {
	id, err := randomID()
	if err != nil {
		return "", err
	}
	name := "gofile-" + id
	if err := mysql.RegisterTLSConfig(name, &tls.Config{RootCAs: pool, ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
		return "", fmt.Errorf("MySQL TLS 配置失败: %w", err)
	}
	return name, nil
}

func randomID() (string, error) {
	data := make([]byte, 10)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}

func connectionInfo(connection *Connection) model.RemoteInfo {
	return model.RemoteInfo{ID: connection.ID, Name: connection.Name, Protocol: "mysql", Root: connection.Database, Security: connection.Security, Capabilities: []string{"databases", "tables", "rows", "query", "execute", "relations", "analysis"}, Connected: true, CredentialStorage: connection.CredentialStorage}
}

func ProfileInfo(config Config, identifier string, storage string) model.RemoteInfo {
	name := strings.TrimSpace(config.Name)
	if name == "" {
		name = "MySQL · " + config.Address
	}
	security := "MySQL 使用验证证书与主机名的 TLS"
	if strings.HasPrefix(config.Address, "unix://") {
		security = "本机 MySQL Unix socket"
	} else if config.TLSMode == "disabled" {
		security = "MySQL 使用明文 TCP，凭据与数据可能被网络窃听"
	}
	return model.RemoteInfo{ID: identifier, Name: name, Protocol: "mysql", Root: config.Database, Security: security, Capabilities: []string{"databases", "tables", "rows", "query", "execute", "relations", "analysis"}, Connected: false, CredentialStorage: storage}
}

func (m *Manager) List() []model.RemoteInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]model.RemoteInfo, 0, len(m.connections))
	for _, connection := range m.connections {
		out = append(out, connectionInfo(connection))
	}
	return out
}

func (m *Manager) Get(id string) (*Connection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	connection, ok := m.connections[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	return connection, nil
}

// SetCredentialStorage 在管理器锁保护下更新连接信息的凭据存储位置。
// 连接对象会同时被 List 并发读取，直接写字段会产生数据竞争。
func (m *Manager) SetCredentialStorage(id, storage string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if connection, ok := m.connections[id]; ok {
		connection.CredentialStorage = storage
	}
}

func (m *Manager) Disconnect(id string) error {
	m.mu.Lock()
	connection, ok := m.connections[id]
	delete(m.connections, id)
	m.mu.Unlock()
	if !ok {
		return os.ErrNotExist
	}
	return connection.close()
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, connection := range m.connections {
		connection.close()
		delete(m.connections, id)
	}
}

func (c *Connection) close() error {
	if c.tlsName != "" {
		mysql.DeregisterTLSConfig(c.tlsName)
	}
	if c.db != nil {
		return c.db.Close()
	}
	return nil
}

func PublicError(err error) error {
	var mysqlError *mysql.MySQLError
	if errors.As(err, &mysqlError) {
		message := mysqlError.Message
		if len(message) > 512 {
			message = message[:512]
		}
		return fmt.Errorf("MySQL %d: %s", mysqlError.Number, message)
	}
	if err == nil {
		return nil
	}
	return errors.New("MySQL 操作失败，请检查连接、权限和超时设置")
}
