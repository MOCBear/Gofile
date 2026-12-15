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

type Service struct {
	primary Backend
	memory  *MemoryBackend
	enabled func() bool
}

func NewService(primary Backend, enabled func() bool) *Service {
	if primary == nil {
		primary = keyringBackend{}
	}
	if enabled == nil {
		enabled = func() bool { return true }
	}
	return &Service{primary: primary, memory: NewMemoryBackend(), enabled: enabled}
}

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
