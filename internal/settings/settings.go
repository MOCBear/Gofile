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

func Defaults() Settings {
	return Settings{MySQLEnabled: true, MySQLWrites: true, AnalysisEnabled: true, QueryHistory: false, PageSize: 100, QueryTimeoutSeconds: 30, MaxConnections: 4, AnalysisSampleSize: 5000, KeyringEnabled: true}
}

type Manager struct {
	mu       sync.RWMutex
	path     string
	settings Settings
}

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

func (m *Manager) Get() Settings {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.settings
}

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
