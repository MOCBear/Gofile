package proxycore

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"gofile/internal/downloadnet"
)

func fakeRelease(t *testing.T, executable []byte) (releaseArtifact, []byte) {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(executable); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	compressedHash := sha256.Sum256(compressed.Bytes())
	executableHash := sha256.Sum256(executable)
	return releaseArtifact{name: "fake.gz", compressedSHA256: hex.EncodeToString(compressedHash[:]), executableSHA256: hex.EncodeToString(executableHash[:])}, compressed.Bytes()
}

func fakeCoreExecutable() []byte {
	return []byte(`#!/usr/bin/env python3
import re, signal, socket, sys
config = open(sys.argv[4]).read()
port = int(re.search(r"mixed-port:\s*(\d+)", config).group(1))
server = socket.socket()
server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
server.bind(("127.0.0.1", port))
server.listen()
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
while True:
    connection, _ = server.accept()
    connection.close()
`)
}

func TestInstallStartAndCloseCore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake core uses Python shebang")
	}
	artifact, compressed := fakeRelease(t, fakeCoreExecutable())
	release := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(compressed)
	}))
	defer release.Close()
	manager := NewManager(t.TempDir())
	manager.releaseURL = release.URL
	manager.artifact = &artifact
	if err := manager.Install(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if !manager.Installed() || manager.Status().Version != coreVersion {
		t.Fatalf("unexpected status: %#v", manager.Status())
	}
	node := downloadnet.Node{Name: "test", Type: "ss", Supported: true, RequiresCore: true, Raw: map[string]any{"name": "test", "type": "ss", "server": "127.0.0.1", "port": 8388}}
	connection, err := manager.Start(context.Background(), node)
	if err != nil {
		t.Fatal(err)
	}
	if connection.HTTPProxy == nil || connection.SOCKSProxy == nil || connection.HTTPProxy.User == nil {
		t.Fatalf("missing authenticated local endpoints: %#v", connection)
	}
	if manager.ActiveProcesses() != 1 {
		t.Fatalf("active processes=%d", manager.ActiveProcesses())
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	if manager.ActiveProcesses() != 0 {
		t.Fatalf("process not released: %d", manager.ActiveProcesses())
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInstallRejectsDigestMismatch(t *testing.T) {
	artifact, compressed := fakeRelease(t, fakeCoreExecutable())
	artifact.executableSHA256 = strings.Repeat("0", 64)
	release := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(compressed)
	}))
	defer release.Close()
	manager := NewManager(t.TempDir())
	manager.releaseURL = release.URL
	manager.artifact = &artifact
	if err := manager.Install(context.Background(), nil); err == nil {
		t.Fatal("digest mismatch accepted")
	}
	if manager.Installed() {
		t.Fatal("invalid core was installed")
	}
}

func TestCoreStartHonorsCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake core uses Python shebang")
	}
	artifact, _ := fakeRelease(t, fakeCoreExecutable())
	manager := NewManager(t.TempDir())
	manager.artifact = &artifact
	if err := os.MkdirAll(manager.directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manager.binaryPath(), fakeCoreExecutable(), 0o700); err != nil {
		t.Fatal(err)
	}
	node := downloadnet.Node{Name: "test", Type: "ss", Supported: true, RequiresCore: true, Raw: map[string]any{"name": "test", "type": "ss"}}
	connection, err := manager.Start(context.Background(), node)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()
	if manager.ActiveProcesses() != 0 {
		t.Fatal("active process remained after close")
	}
}

func TestRealCoreReleaseInstall(t *testing.T) {
	if os.Getenv("GOFILE_CORE_REAL_TEST") != "1" {
		t.Skip("set GOFILE_CORE_REAL_TEST=1 to download the pinned release")
	}
	manager := NewManager(t.TempDir())
	defer manager.Close()
	if err := manager.Install(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if !manager.Installed() {
		t.Fatal("core was not installed")
	}
}
