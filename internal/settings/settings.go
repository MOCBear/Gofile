package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// Settings 是非敏感的服务端偏好集合，通过 /api/settings 读写并持久化。
// 开关字段用于在服务层二次限制功能；密码、Token 等敏感信息不在此结构内。
type Settings struct {
	MySQLEnabled         bool `json:"mysqlEnabled"`
	MySQLWrites          bool `json:"mysqlWrites"`
	AnalysisEnabled      bool `json:"analysisEnabled"`
	QueryHistory         bool `json:"queryHistory"`
	PageSize             int  `json:"pageSize"`
	QueryTimeoutSeconds  int  `json:"queryTimeoutSeconds"`
	MaxConnections       int  `json:"maxConnections"`
	AnalysisSampleSize   int  `json:"analysisSampleSize"`
	FullSubscriptionCore bool `json:"fullSubscriptionCore"`
	KeyringEnabled       bool `json:"keyringEnabled"`
}

// Defaults 返回安全默认值：MySQL/写入/分析启用，页大小 100、查询超时 30 秒、
// 最多 4 个连接、分析样本 5000、完整订阅核心关闭、钥匙串启用。
func Defaults() Settings {
	return Settings{MySQLEnabled: true, MySQLWrites: true, AnalysisEnabled: true, QueryHistory: false, PageSize: 100, QueryTimeoutSeconds: 30, MaxConnections: 4, AnalysisSampleSize: 5000, KeyringEnabled: true}
}

// Manager 并发安全地保存当前设置与其文件路径。
// 路径为空时仅在内存中生效（例如未提供配置目录的测试场景）。
type Manager struct {
	mu       sync.RWMutex
	path     string
	settings Settings
}

// NewManager 读取并校验设置文件。文件不存在时使用默认值；读取失败直接返回错误；
// JSON 损坏、包含未知字段/尾随内容或字段越界时把内存值恢复为默认值并返回错误，
// 调用方通常记录警告后继续使用默认值启动。
func NewManager(path string) (*Manager, error) {
	manager := &Manager{path: path, settings: Defaults()}
	if path == "" {
		return manager, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return manager, nil
	}
	if err != nil {
		return manager, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manager.settings); err != nil {
		manager.settings = Defaults()
		return manager, errors.New("设置文件损坏，已恢复默认值")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		manager.settings = Defaults()
		return manager, errors.New("设置文件包含额外内容，已恢复默认值")
	}
	if err := Validate(manager.settings); err != nil {
		manager.settings = Defaults()
		return manager, err
	}
	return manager, nil
}

// Validate 检查设置字段范围：页大小 10–200、查询超时 5–120 秒、
// 最大连接数 1–4、分析样本量 100–5000。
func Validate(value Settings) error {
	if value.PageSize < 10 || value.PageSize > 200 {
		return errors.New("MySQL 页大小必须在 10–200 之间")
	}
	if value.QueryTimeoutSeconds < 5 || value.QueryTimeoutSeconds > 120 {
		return errors.New("MySQL 查询超时必须在 5–120 秒之间")
	}
	if value.MaxConnections < 1 || value.MaxConnections > 4 {
		return errors.New("MySQL 连接位置必须在 1–4 之间")
	}
	if value.AnalysisSampleSize < 100 || value.AnalysisSampleSize > 5000 {
		return errors.New("分析样本量必须在 100–5000 之间")
	}
	return nil
}

// Get 返回当前设置的字段值快照。
func (m *Manager) Get() Settings {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.settings
}

// Update 校验新设置后持久化（若配置了路径）再更新内存值。
// 写入使用同目录 0600 临时文件、fsync 与原子重命名；
// 任一步失败都不会改变内存中的旧设置。
func (m *Manager) Update(value Settings) error {
	if err := Validate(value); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.path != "" {
		if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
			return err
		}
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
		temp, err := os.CreateTemp(filepath.Dir(m.path), ".settings-*")
		if err != nil {
			return err
		}
		name := temp.Name()
		defer os.Remove(name)
		if err := temp.Chmod(0o600); err != nil {
			temp.Close()
			return err
		}
		if _, err := temp.Write(data); err != nil {
			temp.Close()
			return err
		}
		if err := temp.Sync(); err != nil {
			temp.Close()
			return err
		}
		if err := temp.Close(); err != nil {
			return err
		}
		if err := os.Rename(name, m.path); err != nil {
			return err
		}
	}
	m.settings = value
	return nil
}
