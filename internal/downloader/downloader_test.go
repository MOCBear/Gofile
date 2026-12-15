package downloader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gofile/internal/downloadnet"
	"gofile/internal/fsstore"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

func newDownloadStore(t *testing.T) (*fsstore.Store, string) {
	t.Helper()
	root := t.TempDir()
	store, err := fsstore.New(root)
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

func TestValidateDownloadRequest(t *testing.T) {
	valid := []Request{
		{URL: "https://example.com/file.zip"},
		{URL: "http://127.0.0.1:8080/file.txt", Name: "saved.txt"},
		{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"},
		{URL: "https://example.com/file.zip", Segments: intValue(1)},
		{URL: "https://example.com/file.zip", Segments: intValue(8), Network: downloadnet.Selection{Mode: "manual", ProxyURL: "socks5://127.0.0.1:1080"}},
	}
	for _, req := range valid {
		if err := Validate(req); err != nil {
			t.Errorf("valid request rejected: %#v: %v", req, err)
		}
	}
	invalid := []Request{
		{URL: "file:///etc/passwd"},
		{URL: "https://"},
		{URL: "https://user:pass@example.com/file"},
		{URL: "magnet:?dn=missing-hash"},
		{URL: "https://example.com/file", Name: "../escape"},
		{URL: "https://example.com/file", Segments: intValue(0)},
		{URL: "https://example.com/file", Segments: intValue(-1)},
		{URL: "https://example.com/file", Segments: intValue(9)},
		{URL: "https://example.com/file", Network: downloadnet.Selection{Mode: "direct", ProxyURL: "http://127.0.0.1:8080"}},
	}
	for _, req := range invalid {
		if err := Validate(req); err == nil {
			t.Errorf("invalid request accepted: %#v", req)
		}
	}
}

func TestMagnetRejectsHTTPProxyWithoutDirectFallback(t *testing.T) {
	manager := downloadnet.NewManager()
	connection, err := manager.Connect(context.Background(), downloadnet.Selection{Mode: "manual", ProxyURL: "http://127.0.0.1:8080"})
	if err != nil {
		t.Fatal(err)
	}
	store, _ := newDownloadStore(t)
	req := Request{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Segments: intValue(2), Connection: connection}
	if err := Download(context.Background(), store, req, 1<<20, nil); err == nil || !strings.Contains(err.Error(), "SOCKS5") {
		t.Fatalf("expected SOCKS5-only error, got %v", err)
	}
}

func TestDownloadRejectsOverflowingLimit(t *testing.T) {
	store, _ := newDownloadStore(t)
	if err := Download(context.Background(), store, Request{URL: "https://example.com/file"}, int64(^uint64(0)>>1), nil); err == nil {
		t.Fatal("expected overflowing download limit to be rejected")
	}
}

func TestHTTPDownloadAndConflict(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/file", http.StatusFound)
			return
		}
		if r.URL.Path == "/large" {
			_, _ = w.Write([]byte("too large"))
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="hello.txt"`)
		_, _ = w.Write([]byte("downloaded content"))
	}))
	defer source.Close()
	store, root := newDownloadStore(t)
	progressCalled := false
	err := Download(context.Background(), store, Request{URL: source.URL + "/redirect"}, 1024, func(_ string, _ float64) { progressCalled = true })
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "hello.txt"))
	if err != nil || string(data) != "downloaded content" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	if !progressCalled {
		t.Fatal("progress callback was not called")
	}
	if err := Download(context.Background(), store, Request{URL: source.URL + "/file"}, 1024, nil); !errors.Is(err, fsstore.ErrConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	if err := Download(context.Background(), store, Request{URL: source.URL + "/large"}, 4, nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected size limit, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "large")); !os.IsNotExist(err) {
		t.Fatalf("partial large download remains: %v", err)
	}
}

func TestHTTPDownloadCancellation(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer source.Close()
	store, root := newDownloadStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := Download(ctx, store, Request{URL: source.URL, Name: "cancelled.bin"}, 2048, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "cancelled.bin")); !os.IsNotExist(err) {
		t.Fatalf("cancelled download remains: %v", err)
	}
}

func TestMagnetExperimentalSegmentsOverSOCKS5(t *testing.T) {
	seedDirectory := t.TempDir()
	seedFile := filepath.Join(seedDirectory, "seed.txt")
	content := strings.Repeat("GoFile segmented proxied BitTorrent transfer\n", 2000)
	if err := os.WriteFile(seedFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 * 1024}
	if err := info.BuildFromFilePath(seedFile); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	meta := &metainfo.MetaInfo{InfoBytes: infoBytes}
	config := torrent.TestingConfig(t)
	config.DataDir = seedDirectory
	config.Seed = true
	config.DropMutuallyCompletePeers = false
	config.MaxAllocPeerRequestDataPerConn = 1 << 20
	seeder, err := torrent.NewClient(config)
	if err != nil {
		t.Fatal(err)
	}
	defer seeder.Close()
	seeded, err := seeder.AddTorrent(meta)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-seeded.Complete().On():
	case <-time.After(5 * time.Second):
		t.Fatal("local seeder did not become complete")
	}
	proxyAddress, proxyConnections := startSOCKS5Tunnel(t)
	manager := downloadnet.NewManager()
	connection, err := manager.Connect(context.Background(), downloadnet.Selection{Mode: "manual", ProxyURL: "socks5://" + proxyAddress})
	if err != nil {
		t.Fatal(err)
	}
	store, root := newDownloadStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	magnet := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=seed.txt", meta.HashInfoBytes().HexString())
	experimentalProgress := false
	err = downloadMagnetConfigured(ctx, store, Request{URL: magnet, Segments: intValue(2), Connection: connection}, 1<<20, func(message string, _ float64) {
		experimentalProgress = experimentalProgress || strings.Contains(message, "实验分片")
	}, func(_ *torrent.Client, item *torrent.Torrent) {
		item.AddClientPeer(seeder)
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "seed.txt"))
	if err != nil || string(data) != content || proxyConnections.Load() == 0 || !experimentalProgress {
		t.Fatalf("BT data length=%d err=%v proxy=%d experimental=%v", len(data), err, proxyConnections.Load(), experimentalProgress)
	}
}

func TestMagnetDownloadFromLocalSeeder(t *testing.T) {
	seedDirectory := t.TempDir()
	seedFile := filepath.Join(seedDirectory, "seed.txt")
	content := strings.Repeat("GoFile local BitTorrent transfer\n", 1000)
	if err := os.WriteFile(seedFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 * 1024}
	if err := info.BuildFromFilePath(seedFile); err != nil {
		t.Fatal(err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	meta := &metainfo.MetaInfo{InfoBytes: infoBytes}
	config := torrent.TestingConfig(t)
	config.DataDir = seedDirectory
	config.Seed = true
	config.DropMutuallyCompletePeers = false
	config.MaxAllocPeerRequestDataPerConn = 1 << 20
	config.KeepAliveTimeout = time.Minute
	seeder, err := torrent.NewClient(config)
	if err != nil {
		t.Fatal(err)
	}
	defer seeder.Close()
	seeded, err := seeder.AddTorrent(meta)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-seeded.Complete().On():
	case <-time.After(5 * time.Second):
		t.Fatal("local seeder did not become complete")
	}
	store, root := newDownloadStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	magnet := fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=seed.txt", meta.HashInfoBytes().HexString())
	err = downloadMagnetConfigured(ctx, store, Request{URL: magnet}, 1<<20, func(_ string, _ float64) {}, func(_ *torrent.Client, item *torrent.Torrent) {
		item.AddClientPeer(seeder)
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "seed.txt"))
	if err != nil || string(data) != content {
		t.Fatalf("BT data length=%d err=%v", len(data), err)
	}
}
