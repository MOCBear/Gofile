package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func resumeTestData(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i % 251)
	}
	return data
}

func newResumeSource(t *testing.T, data []byte, supportRange bool) (*httptest.Server, *atomic.Int64, *atomic.Value) {
	t.Helper()
	var requests atomic.Int64
	var lastRange atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		lastRange.Store(r.Header.Get("Range"))
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Mon, 14 Dec 2026 00:00:00 GMT")
		offset := 0
		if supportRange && r.Header.Get("Range") != "" {
			if r.Header.Get("If-Range") != `"v1"` {
				http.Error(w, "validator mismatch", http.StatusPreconditionFailed)
				return
			}
			_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &offset)
			if offset > 0 && offset < len(data) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, len(data)-1, len(data)))
				w.WriteHeader(http.StatusPartialContent)
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)-offset))
		for start := offset; start < len(data); start += 64 * 1024 {
			if r.Context().Err() != nil {
				return
			}
			end := start + 64*1024
			if end > len(data) {
				end = len(data)
			}
			_, _ = w.Write(data[start:end])
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			time.Sleep(2 * time.Millisecond)
		}
	}))
	t.Cleanup(server.Close)
	return server, &requests, &lastRange
}

func TestHTTPResumeAfterCancellation(t *testing.T) {
	data := resumeTestData(512 * 1024)
	source, requests, lastRange := newResumeSource(t, data, true)
	store, root := newDownloadStore(t)
	cache := t.TempDir()
	req := Request{URL: source.URL + "/resume.bin", Name: "resume.bin"}
	ctx, cancel := context.WithCancel(context.Background())
	first := true
	err := DownloadWithCache(ctx, store, req, int64(len(data)), cache, func(_ string, percent float64) {
		if first && percent > 0 {
			cancel()
			first = false
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "resume.bin")); !os.IsNotExist(err) {
		t.Fatalf("partial target was committed: %v", err)
	}
	partial, err := newResumeCache(cache, req)
	if err != nil || partial.Offset <= 0 || partial.Offset >= int64(len(data)) {
		t.Fatalf("unexpected partial offset=%d err=%v", partial.Offset, err)
	}
	expectedRange := fmt.Sprintf("bytes=%d-", partial.Offset)
	if err := DownloadWithCache(context.Background(), store, req, int64(len(data)), cache, nil); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(root, "resume.bin"))
	if err != nil || string(actual) != string(data) {
		t.Fatalf("resumed data mismatch len=%d err=%v", len(actual), err)
	}
	if requests.Load() != 2 {
		t.Fatalf("request count=%d", requests.Load())
	}
	if lastRange.Load() != expectedRange {
		t.Fatalf("range=%v expected=%q", lastRange.Load(), expectedRange)
	}
	files, err := os.ReadDir(cache)
	if err != nil || len(files) != 0 {
		t.Fatalf("resume cache was not cleaned: %v", err)
	}
}

func TestHTTPResumeFallbackWhenRangeIgnored(t *testing.T) {
	data := resumeTestData(256 * 1024)
	source, requests, _ := newResumeSource(t, data, false)
	store, root := newDownloadStore(t)
	cache := t.TempDir()
	req := Request{URL: source.URL + "/fallback.bin", Name: "fallback.bin"}
	ctx, cancel := context.WithCancel(context.Background())
	first := true
	_ = DownloadWithCache(ctx, store, req, int64(len(data)), cache, func(_ string, percent float64) {
		if first && percent > 0 {
			cancel()
			first = false
		}
	})
	if err := DownloadWithCache(context.Background(), store, req, int64(len(data)), cache, nil); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(root, "fallback.bin"))
	if err != nil || string(actual) != string(data) {
		t.Fatalf("fallback data mismatch len=%d err=%v", len(actual), err)
	}
	if requests.Load() != 2 {
		t.Fatalf("request count=%d", requests.Load())
	}
}

func TestHTTPResumeRejectsMismatchedContentRange(t *testing.T) {
	store, root := newDownloadStore(t)
	cache := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", "bytes 999-1000/1001")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("xx"))
	}))
	defer server.Close()
	req := Request{URL: server.URL, Name: "safe.bin"}
	state, err := newResumeCache(cache, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state.file, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	state.Offset = 7
	state.Meta = resumeMetadata{Name: "safe.bin", ETag: `"v1"`, Total: 100}
	if err := state.save(); err != nil {
		t.Fatal(err)
	}
	if err := DownloadWithCache(context.Background(), store, req, 1000, cache, nil); err == nil {
		t.Fatal("mismatched range was accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "safe.bin")); !os.IsNotExist(err) {
		t.Fatalf("invalid target exists: %v", err)
	}
}

func TestParseContentRangeAndShortWrite(t *testing.T) {
	start, end, total, err := parseContentRange("bytes 64-127/256")
	if err != nil || start != 64 || end != 127 || total != 256 {
		t.Fatalf("range=%d-%d/%d err=%v", start, end, total, err)
	}
	for _, invalid := range []string{"", "bytes 9-2/100", "bytes -1/100", "bytes 1-200/100"} {
		if _, _, _, err := parseContentRange(invalid); err == nil {
			t.Fatalf("invalid range accepted: %q", invalid)
		}
	}
	_, err = copyWithProgress(context.Background(), shortWriter{}, strings.NewReader("data"), 4, nil)
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write error=%v", err)
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return 0, nil }
