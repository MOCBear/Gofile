package secrets

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"

	"github.com/zalando/go-keyring"
)

const (
	StorageKeyring = "keyring"
	StorageMemory  = "memory"
	serviceName    = "GoFile"
)

// ErrNotFound 表示秘密引用在钥匙串与内存后端中都不存在。
var ErrNotFound = errors.New("秘密引用不存在")

type Backend interface {
	Set(reference, value string) error
	Get(reference string) (string, error)
	Delete(reference string) error
}

type keyringBackend struct{}

func (keyringBackend) Set(reference, value string) error {
	return keyring.Set(serviceName, reference, value)
}

func (keyringBackend) Get(reference string) (string, error) {
	value, err := keyring.Get(serviceName, reference)
	if err != nil {
		return "", ErrNotFound
	}
	return value, nil
}

func (keyringBackend) Delete(reference string) error {
	if err := keyring.Delete(serviceName, reference); err != nil {
		return ErrNotFound
	}
	return nil
}

type MemoryBackend struct {
	mu     sync.RWMutex
	values map[string]string
}

func NewMemoryBackend() *MemoryBackend {
	return &MemoryBackend{values: make(map[string]string)}
}

func (m *MemoryBackend) Set(reference, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[reference] = value
	return nil
}

func (m *MemoryBackend) Get(reference string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	value, ok := m.values[reference]
	if !ok {
		return "", ErrNotFound
	}
	return value, nil
}

func (m *MemoryBackend) Delete(reference string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.values[reference]; !ok {
		return ErrNotFound
	}
	delete(m.values, reference)
	return nil
}

// Service 统一处理秘密的写入、读取与删除。
// primary 通常是系统钥匙串，memory 是进程内降级存储；enabled 控制是否尝试钥匙串。
// 秘密值可能只在内存中（钥匙串不可用或写入失败），此时进程重启后需要重新录入。
type Service struct {
	primary Backend
	memory  *MemoryBackend
	enabled func() bool
}

// NewService 创建秘密服务。primary 为 nil 时使用系统钥匙串后端；
// enabled 为 nil 时默认启用钥匙串。
func NewService(primary Backend, enabled func() bool) *Service {
	if primary == nil {
		primary = keyringBackend{}
	}
	if enabled == nil {
		enabled = func() bool { return true }
	}
	return &Service{primary: primary, memory: NewMemoryBackend(), enabled: enabled}
}

// Put 生成随机引用名并保存秘密值。优先写入钥匙串；钥匙串被禁用或写入失败时
// 写入内存后端。返回值依次为引用名与实际存储位置（StorageKeyring/StorageMemory）。
// 写入内存失败只可能来自随机数生成失败，此时返回错误。
func (s *Service) Put(kind, value string) (string, string, error) {
	reference, err := newReference(kind)
	if err != nil {
		return "", "", err
	}
	if s.enabled() {
		if err := s.primary.Set(reference, value); err == nil {
			return reference, StorageKeyring, nil
		}
	}
	if err := s.memory.Set(reference, value); err != nil {
		return "", "", err
	}
	return reference, StorageMemory, nil
}

// Get 按引用名读取秘密值：启用钥匙串时先查钥匙串，未命中或不可用时查内存；
// 空引用返回空字符串与 nil 错误。
func (s *Service) Get(reference string) (string, error) {
	if reference == "" {
		return "", nil
	}
	if s.enabled() {
		if value, err := s.primary.Get(reference); err == nil {
			return value, nil
		}
	}
	return s.memory.Get(reference)
}

// Delete 同时尝试删除钥匙串与内存中的引用；任一处成功即视为成功，
// 两处都不存在时返回 ErrNotFound。
func (s *Service) Delete(reference string) error {
	if reference == "" {
		return nil
	}
	primaryErr := s.primary.Delete(reference)
	memoryErr := s.memory.Delete(reference)
	if primaryErr != nil && memoryErr != nil {
		return ErrNotFound
	}
	return nil
}

// newReference 生成“清理后的类型-随机 16 字节十六进制”引用名；
// 引用名本身不暴露秘密内容。
func newReference(kind string) (string, error) {
	data := make([]byte, 16)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	kind = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(kind))
	return kind + "-" + hex.EncodeToString(data), nil
}
