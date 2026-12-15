package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsPersistenceAndValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	manager, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	value := manager.Get()
	value.PageSize = 50
	value.MaxConnections = 2
	value.AnalysisSampleSize = 1000
	if err := manager.Update(value); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Get().PageSize != 50 || reloaded.Get().MaxConnections != 2 || reloaded.Get().AnalysisSampleSize != 1000 {
		t.Fatalf("unexpected settings: %#v", reloaded.Get())
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("settings permissions=%v err=%v", info.Mode(), err)
	}
	value.PageSize = 201
	if err := manager.Update(value); err == nil {
		t.Fatal("invalid page size accepted")
	}
}

func TestSettingsRejectsTrailingJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"mysqlEnabled":false} {"mysqlWrites":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewManager(path); err == nil {
		t.Fatal("trailing JSON accepted")
	}
	manager, _ := NewManager(path)
	if !manager.Get().MySQLEnabled {
		t.Fatal("defaults were not restored after trailing JSON")
	}
}

func TestSettingsCorruptFileFallsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewManager(path); err == nil {
		t.Fatal("unknown settings field accepted")
	}
	manager, _ := NewManager(path)
	if !manager.Get().MySQLEnabled {
		t.Fatal("defaults were not restored")
	}
}
