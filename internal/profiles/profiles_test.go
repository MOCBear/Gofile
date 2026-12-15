package profiles

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorePersistenceAndSecretRejection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	config := json.RawMessage(`{"protocol":"sftp","password":"","hostKey":"public"}`)
	record := Record{Kind: "remote", ID: "one", SecretRef: "remote-ref", Config: config}
	if err := store.Add(record); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := reloaded.Get("remote", "one")
	if err != nil || loaded.SecretRef != "remote-ref" {
		t.Fatalf("record=%#v err=%v", loaded, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "secret-value") {
		t.Fatalf("unexpected profile data: %s err=%v", data, err)
	}
	if err := reloaded.Add(Record{Kind: "remote", ID: "bad", Config: json.RawMessage(`{"password":"secret-value"}`)}); err == nil {
		t.Fatal("plaintext password accepted")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("permissions=%v err=%v", info.Mode(), err)
	}
	if err := reloaded.Delete("remote", "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.Get("remote", "one"); err == nil {
		t.Fatal("deleted profile remained")
	}
}
