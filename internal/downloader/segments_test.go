package downloader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type segmentSource struct {
	server    *httptest.Server
	mu        sync.Mutex
	ranges    []string
	active    atomic.Int32
	maxActive atomic.Int32
	delay     time.Duration
	omitRange bool
}

func newSegmentSource(t *testing.T, data []byte, supportRange bool) *segmentSource {
	t.Helper()
	source := &segmentSource{}
	source.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"segments-v1"`)
		w.Header().Set("Last-Modified", "Mon, 14 Dec 2026 00:00:00 GMT")
		w.Header().Set("Accept-Ranges", "bytes")
		rangeValue := r.Header.Get("Range")
		if rangeValue == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			if supportRange {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
				return
			}
			_, _ = w.Write(data)
			return
		}
		source.mu.Lock()
		source.ranges = append(source.ranges, rangeValue)
		source.mu.Unlock()
		if !supportRange {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
			return
		}
		if r.Header.Get("If-Range") != `"segments-v1"` {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		var start, end int
		if _, err := fmt.Sscanf(rangeValue, "bytes=%d-%d", &start, &end); err != nil || start < 0 || end < start || end >= len(data) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		active := source.active.Add(1)
		defer source.active.Add(-1)
		for {
			maximum := source.maxActive.Load()
			if active <= maximum || source.maxActive.CompareAndSwap(maximum, active) {
				break
			}
		}
		for position := start; position <= end; {
			next := min(position+16*1024, end+1)
			_, _ = w.Write(data[position:next])
			w.(http.Flusher).Flush()
			position = next
			if source.delay > 0 {
				time.Sleep(source.delay)
			}
			if r.Context().Err() != nil {
				return
			}
		}
	}))
	t.Cleanup(source.server.Close)
	return source
}

func intValue(value int) *int { return &value }

func TestHTTPDynamicSegments(t *testing.T) {
	data := resumeTestData(8 * 1024 * 1024)
	source := newSegmentSource(t, data, true)
	source.delay = 2 * time.Millisecond
	store, root := newDownloadStore(t)
	cache := t.TempDir()
	req := Request{URL: source.server.URL + "/segments.bin", Name: "segments.bin", Segments: intValue(4)}
	if err := DownloadWithCache(context.Background(), store, req, int64(len(data)), cache, nil); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(root, "segments.bin"))
	if err != nil || string(actual) != string(data) {
		t.Fatalf("segmented data mismatch len=%d err=%v", len(actual), err)
	}
	if source.maxActive.Load() < 2 {
		t.Fatalf("range requests did not run concurrently: %d", source.maxActive.Load())
	}
	source.mu.Lock()
	count := len(source.ranges)
	source.mu.Unlock()
	if count < 4 {
		t.Fatalf("unexpected range request count: %d", count)
	}
	files, err := os.ReadDir(cache)
	if err != nil || len(files) != 0 {
		t.Fatalf("segment cache not cleaned: %v", err)
	}
}

func TestHTTPSegmentsPauseAndResumeWithDifferentConcurrency(t *testing.T) {
	data := resumeTestData(8 * 1024 * 1024)
	source := newSegmentSource(t, data, true)
	source.delay = 3 * time.Millisecond
	store, root := newDownloadStore(t)
	cache := t.TempDir()
	req := Request{URL: source.server.URL + "/resume-segments.bin", Name: "resume-segments.bin", Segments: intValue(4)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	once := false
	err := DownloadWithCache(ctx, store, req, int64(len(data)), cache, func(_ string, percent float64) {
		if !once && percent > 3 {
			once = true
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	state, err := newResumeCache(cache, req)
	if err != nil || len(state.Meta.Segments) == 0 {
		t.Fatalf("missing segment state: %#v err=%v", state, err)
	}
	complete := 0
	for _, segment := range state.Meta.Segments {
		complete += int(segment.Next - segment.Start)
	}
	if complete <= 0 || complete >= len(data) {
		t.Fatalf("unexpected saved progress: %d", complete)
	}
	req.Segments = intValue(2)
	if err := DownloadWithCache(context.Background(), store, req, int64(len(data)), cache, nil); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(root, "resume-segments.bin"))
	if err != nil || string(actual) != string(data) {
		t.Fatalf("resumed segment data mismatch len=%d err=%v", len(actual), err)
	}
}

func TestHTTPSegmentsFallbackAndValidatorRequirement(t *testing.T) {
	data := resumeTestData(2 * 1024 * 1024)
	source := newSegmentSource(t, data, false)
	store, root := newDownloadStore(t)
	req := Request{URL: source.server.URL + "/fallback.bin", Name: "fallback.bin", Segments: intValue(8)}
	if err := DownloadWithCache(context.Background(), store, req, int64(len(data)), t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(root, "fallback.bin"))
	if err != nil || string(actual) != string(data) {
		t.Fatalf("fallback mismatch: %v", err)
	}
	withoutValidators := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		_, _ = w.Write(data)
	}))
	defer withoutValidators.Close()
	req = Request{URL: withoutValidators.URL, Name: "single.bin", Segments: intValue(8)}
	if err := DownloadWithCache(context.Background(), store, req, int64(len(data)), t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	actual, err = os.ReadFile(filepath.Join(root, "single.bin"))
	if err != nil || string(actual) != string(data) {
		t.Fatalf("single fallback mismatch: %v", err)
	}
}

func TestHTTPSegmentsRejectInvalidRangeAndReset(t *testing.T) {
	data := resumeTestData(2 * 1024 * 1024)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Header.Get("Range") == "" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			return
		}
		w.Header().Set("Content-Range", "bytes 999-1000/1001")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("xx"))
	}))
	defer server.Close()
	store, root := newDownloadStore(t)
	cache := t.TempDir()
	req := Request{URL: server.URL, Name: "invalid.bin", Segments: intValue(4)}
	if err := DownloadWithCache(context.Background(), store, req, int64(len(data)), cache, nil); err == nil || !strings.Contains(err.Error(), "重置") {
		t.Fatalf("invalid range accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "invalid.bin")); !os.IsNotExist(err) {
		t.Fatalf("invalid target exists: %v", err)
	}
	state, err := newResumeCache(cache, req)
	if err != nil || state.Offset != 0 || state.Meta.Mode != "" {
		t.Fatalf("cache not reset: %#v err=%v", state, err)
	}
}

func TestSegmentPlanningAndValidation(t *testing.T) {
	for _, size := range []int64{1, 2 << 20, 16 << 20, 64 << 20, 32 << 30} {
		segments := planSegments(size, 8)
		if len(segments) == 0 || len(segments) > 512 {
			t.Fatalf("size=%d segments=%d", size, len(segments))
		}
		metadata := resumeMetadata{Version: 1, Mode: "segments", Total: size, Segments: segments, ETag: `"v1"`}
		if size > 1 {
			if err := validateSegments(metadata); err != nil {
				t.Fatalf("size=%d: %v", size, err)
			}
		}
	}
	invalid := resumeMetadata{Version: 1, Total: 10, Segments: []segmentMetadata{{Start: 0, End: 20, Next: 0}}}
	if err := validateSegments(invalid); err == nil {
		t.Fatal("out-of-bounds segment accepted")
	}
}

func prepareSingleSegmentCache(t *testing.T, req Request, total int64) string {
	t.Helper()
	directory := t.TempDir()
	cache, err := newResumeCache(directory, req)
	if err != nil {
		t.Fatal(err)
	}
	cache.Meta = resumeMetadata{Version: 1, Mode: "segments", Name: req.Name, ETag: `"v1"`, Total: total, Segments: []segmentMetadata{{Start: 0, End: total - 1, Next: 0}}}
	file, err := os.OpenFile(cache.file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(total); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cache.save(); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestHTTPSegmentsRejectShortAndExtraBodies(t *testing.T) {
	data := resumeTestData(64 * 1024)
	for _, test := range []struct {
		name  string
		extra bool
	}{
		{name: "short"},
		{name: "extra", extra: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("ETag", `"v1"`)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data)))
				if !test.extra {
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				}
				w.WriteHeader(http.StatusPartialContent)
				w.(http.Flusher).Flush()
				if test.extra {
					_, _ = w.Write(append(data, 1))
				} else {
					_, _ = w.Write(data[:len(data)/2])
				}
			}))
			defer server.Close()
			store, root := newDownloadStore(t)
			req := Request{URL: server.URL, Name: test.name + ".bin", Segments: intValue(1)}
			cache := prepareSingleSegmentCache(t, req, int64(len(data)))
			if err := DownloadWithCache(context.Background(), store, req, int64(len(data)), cache, nil); err == nil {
				t.Fatal("invalid body accepted")
			}
			if _, err := os.Stat(filepath.Join(root, req.Name)); !os.IsNotExist(err) {
				t.Fatalf("invalid target committed: %v", err)
			}
			state, err := newResumeCache(cache, req)
			if err != nil {
				t.Fatal(err)
			}
			if test.extra && state.Meta.Mode != "" {
				t.Fatal("extra body did not invalidate cache")
			}
			if !test.extra && (state.Meta.Mode != "segments" || state.Meta.Segments[0].Next == 0) {
				t.Fatal("short body did not retain resumable progress")
			}
		})
	}
}

func TestSegmentCacheFileLossOrTruncationResets(t *testing.T) {
	for _, truncate := range []bool{false, true} {
		req := Request{URL: "https://example.com/file", Name: fmt.Sprintf("cache-%v.bin", truncate), Segments: intValue(1)}
		cache := prepareSingleSegmentCache(t, req, 64*1024)
		state, err := newResumeCache(cache, req)
		if err != nil {
			t.Fatal(err)
		}
		if truncate {
			if err := os.Truncate(state.file, 1); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Remove(state.file); err != nil {
			t.Fatal(err)
		}
		reset, err := newResumeCache(cache, req)
		if err != nil || reset.Meta.Mode != "" || reset.Offset != 0 {
			t.Fatalf("cache was not reset: truncate=%v state=%#v err=%v", truncate, reset, err)
		}
	}
}

func TestSegmentValidatorCannotChangeToWeakETag(t *testing.T) {
	response := &http.Response{Header: make(http.Header)}
	response.Header.Set("ETag", `W/"v2"`)
	_, err := responseValidators(response, resumeMetadata{ETag: `"v1"`})
	if err == nil {
		t.Fatal("weak replacement ETag accepted")
	}
}
