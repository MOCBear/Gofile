package secrets

import (
	"errors"
	"os"
	"testing"
)

type failingBackend struct{}

func (failingBackend) Set(string, string) error   { return errors.New("unavailable") }
func (failingBackend) Get(string) (string, error) { return "", ErrNotFound }
func (failingBackend) Delete(string) error        { return ErrNotFound }

func TestServiceKeyringAndMemoryFallback(t *testing.T) {
	enabled := true
	primary := NewMemoryBackend()
	service := NewService(primary, func() bool { return enabled })
	reference, storage, err := service.Put("remote", "secret-value")
	if err != nil || storage != StorageKeyring {
		t.Fatalf("reference=%s storage=%s err=%v", reference, storage, err)
	}
	value, err := service.Get(reference)
	if err != nil || value != "secret-value" {
		t.Fatalf("value=%q err=%v", value, err)
	}
	enabled = false
	if _, err := service.Get(reference); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read should fail while keyring disabled: %v", err)
	}
	enabled = true
	if err := service.Delete(reference); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Get(reference); !errors.Is(err, ErrNotFound) {
		t.Fatalf("secret was not deleted: %v", err)
	}
	fallback := NewService(failingBackend{}, func() bool { return true })
	reference, storage, err = fallback.Put("proxy", "memory-secret")
	if err != nil || storage != StorageMemory {
		t.Fatalf("fallback storage=%s err=%v", storage, err)
	}
	value, err = fallback.Get(reference)
	if err != nil || value != "memory-secret" {
		t.Fatalf("fallback value=%q err=%v", value, err)
	}
}

func TestRealKeyring(t *testing.T) {
	if os.Getenv("GOFILE_REAL_KEYRING") != "1" {
		t.Skip("set GOFILE_REAL_KEYRING=1 to verify the OS keyring")
	}
	backend := keyringBackend{}
	reference, err := newReference("gofile-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.Set(reference, "temporary-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Delete(reference) })
	value, err := backend.Get(reference)
	if err != nil || value != "temporary-test-secret" {
		t.Fatalf("value=%q err=%v", value, err)
	}
	if err := backend.Delete(reference); err != nil {
		t.Fatal(err)
	}
}
