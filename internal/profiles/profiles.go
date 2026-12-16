package profiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Record 是 profiles.json 中的一条远程位置记录：Kind/ID 定位，
// SecretRef 指向 secrets 中的钥匙串条目，Config 为不含秘密的连接配置 JSON。
type Record struct {
	Kind      string          `json:"kind"`
	ID        string          `json:"id"`
	SecretRef string          `json:"secretRef,omitempty"`
	Config    json.RawMessage `json:"config"`
}

type diskFormat struct {
	Version int      `json:"version"`
	Records []Record `json:"records"`
}

// Store 是一个并发安全的远程位置记录仓库。path 为空时只保存在内存中，
// 适合测试或配置不可用的降级场景；文件写入采用原子替换。
type Store struct {
	mu      sync.RWMutex
	path    string
	records map[string]Record
}

// NewStore 打开或创建配置文件。
//
// 文件不存在时返回空仓库；读取失败、超过 2 MiB、JSON 损坏/含未知字段/尾随内容、
// 版本不支持或任一记录校验失败都会返回错误，调用方需要显式处理（服务层会先尝试
// 隔离损坏文件再重新创建）。空路径返回纯内存仓库且不报错。
func NewStore(path string) (*Store, error) {
	store := &Store{path: path, records: make(map[string]Record)}
	if path == "" {
		return store, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 2<<20 {
		return nil, errors.New("远程位置配置过大")
	}
	var saved diskFormat
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&saved); err != nil {
		return nil, errors.New("远程位置配置损坏")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("远程位置配置包含额外内容")
	}
	if saved.Version != 1 {
		return nil, errors.New("远程位置配置版本不受支持")
	}
	for _, record := range saved.Records {
		if err := validateRecord(record); err != nil {
			return nil, err
		}
		store.records[recordKey(record.Kind, record.ID)] = record
	}
	return store, nil
}

// Add 新增或替换一条记录，并立即持久化。写入失败时回滚内存状态；
// 记录会在变更前经 validateRecord 校验，拒绝包含秘密字段的 Config。
func (s *Store) Add(record Record) error {
	if err := validateRecord(record); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := recordKey(record.Kind, record.ID)
	previous, existed := s.records[key]
	s.records[key] = record
	if err := s.saveLocked(); err != nil {
		if existed {
			s.records[key] = previous
		} else {
			delete(s.records, key)
		}
		return err
	}
	return nil
}

// Get 按类型与 ID 读取记录；不存在返回 os.ErrNotExist。
func (s *Store) Get(kind, id string) (Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.records[recordKey(kind, id)]
	if !ok {
		return Record{}, os.ErrNotExist
	}
	return record, nil
}

// Delete 删除记录并持久化；持久化失败时恢复内存中的原记录。
func (s *Store) Delete(kind, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := recordKey(kind, id)
	previous, ok := s.records[key]
	if !ok {
		return os.ErrNotExist
	}
	delete(s.records, key)
	if err := s.saveLocked(); err != nil {
		s.records[key] = previous
		return err
	}
	return nil
}

// List 返回指定类型的记录快照（顺序不保证）。
func (s *Store) List(kind string) []Record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	records := make([]Record, 0)
	for _, record := range s.records {
		if record.Kind == kind {
			records = append(records, record)
		}
	}
	return records
}

// saveLocked 以 0600 临时文件 + fsync + rename 原子写入全部记录。
// 空路径直接成功（内存模式）。
func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	records := make([]Record, 0, len(s.records))
	for _, record := range s.records {
		records = append(records, record)
	}
	data, err := json.MarshalIndent(diskFormat{Version: 1, Records: records}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(s.path), ".profiles-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}

// validateRecord 校验记录的字段长度、Config 为合法 JSON，并递归拒绝
// password/privateKey/proxyUrl/raw/secret 等非空秘密字段。
func validateRecord(record Record) error {
	if record.Kind == "" || record.ID == "" || len(record.Kind) > 32 || len(record.ID) > 128 || len(record.SecretRef) > 128 || len(record.Config) > 512<<10 {
		return errors.New("远程位置配置字段无效")
	}
	if !json.Valid(record.Config) {
		return errors.New("远程位置配置 JSON 无效")
	}
	var value any
	if err := json.Unmarshal(record.Config, &value); err != nil {
		return err
	}
	return validateNoSecrets(value)
}

func validateNoSecrets(value any) error {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			lower := strings.ToLower(key)
			if text, ok := item.(string); ok && text != "" {
				switch lower {
				case "password", "privatekey", "proxyurl", "raw", "secret":
					return fmt.Errorf("远程位置配置包含秘密字段 %s", key)
				}
			}
			if err := validateNoSecrets(item); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range typed {
			if err := validateNoSecrets(item); err != nil {
				return err
			}
		}
	}
	return nil
}

func recordKey(kind, id string) string { return kind + "\x00" + id }
