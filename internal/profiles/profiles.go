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

type Store struct {
	mu      sync.RWMutex
	path    string
	records map[string]Record
}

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

func (s *Store) Get(kind, id string) (Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.records[recordKey(kind, id)]
	if !ok {
		return Record{}, os.ErrNotExist
	}
	return record, nil
}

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
