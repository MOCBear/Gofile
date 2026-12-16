package appearance

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateRemoteURL(t *testing.T) {
	valid := []string{
		"https://example.com/random",
		"https://images.example.com:8443/wallpaper?token=abc",
	}
	for _, raw := range valid {
		if _, err := validateRemoteURL(raw); err != nil {
			t.Errorf("valid URL %q rejected: %v", raw, err)
		}
	}
	invalid := []string{
		"http://example.com/image",
		"https://user:pass@example.com/image",
		"https://example.com/image#fragment",
		"ftp://example.com/image",
		"https:///missing-host",
		"https://example.com:0/image",
		"javascript:alert(1)",
		"",
	}
	for _, raw := range invalid {
		if _, err := validateRemoteURL(raw); err == nil {
			t.Errorf("invalid URL %q accepted", raw)
		}
	}
}

func TestPublicIPRejectsNonPublicRanges(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.1.1", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "224.0.0.1", "198.18.0.1", "192.0.2.1",
		"::1", "fc00::1", "fe80::1", "ff02::1", "2001:db8::1", "2002:7f00:1::",
		"64:ff9b::7f00:1", "::ffff:127.0.0.1",
	}
	for _, raw := range blocked {
		if publicIP(net.ParseIP(raw)) {
			t.Errorf("non-public address %s allowed", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if !publicIP(net.ParseIP(raw)) {
			t.Errorf("public address %s blocked", raw)
		}
	}
}

func TestFetchDirectJSONAndRedirect(t *testing.T) {
	imageData := pngForTest(t, 32, 32)
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/image":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(imageData)
		case "/json":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"url":"` + server.URL + `/image","extra":1}`))
		case "/nested-json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"url":"` + server.URL + `/json"}`))
		case "/slow-json":
			time.Sleep(150 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"url":"` + server.URL + `/image"}`))
		case "/json-missing":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"other":"value"}`))
		case "/json-relative":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"url":"/image"}`))
		case "/json-to-http":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"url":"http://example.com/image"}`))
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html></html>"))
		case "/plain-image":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(imageData)
		case "/redirect":
			http.Redirect(w, r, "/image", http.StatusFound)
		case "/bad-image":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("bad"))
		case "/error":
			http.Error(w, "upstream token=secret", http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	client := server.Client()
	client.CheckRedirect = safeRedirect
	fetcher := newTestFetcher(client, 2*time.Second)

	for _, endpoint := range []string{"/image", "/json", "/redirect"} {
		image, err := fetcher.Fetch(context.Background(), server.URL+endpoint)
		if err != nil {
			t.Fatalf("fetch %s failed: %v", endpoint, err)
		}
		if image.ContentType != ContentPNG || !bytes.Equal(image.Data, imageData) {
			t.Fatalf("fetch %s returned unexpected image", endpoint)
		}
	}
	failures := []string{"/nested-json", "/json-missing", "/json-relative", "/json-to-http", "/html", "/plain-image", "/bad-image", "/error"}
	for _, endpoint := range failures {
		_, err := fetcher.Fetch(context.Background(), server.URL+endpoint)
		if err == nil {
			t.Errorf("endpoint %s unexpectedly succeeded", endpoint)
			continue
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), server.URL) {
			t.Errorf("error for %s leaked internal detail: %v", endpoint, err)
		}
	}
}

func TestFetchTimeout(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer server.Close()
	fetcher := newTestFetcher(server.Client(), 20*time.Millisecond)
	_, err := fetcher.Fetch(context.Background(), server.URL+"/slow-json")
	var public *ClientError
	if !errors.As(err, &public) || public.Status != http.StatusGatewayTimeout {
		t.Fatalf("timeout status=%v err=%v", public, err)
	}
}

func TestFetchRejectsHTTPRedirectAndStripsReferer(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngForTest(t, 8, 8))
	}))
	defer plain.Close()
	var targetReferer atomic.Value
	var redirector *httptest.Server
	redirector = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-http":
			http.Redirect(w, r, plain.URL+"/image", http.StatusFound)
		case "/to-local":
			http.Redirect(w, r, redirector.URL+"/target", http.StatusFound)
		case "/target":
			targetReferer.Store(r.Header.Get("Referer"))
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngForTest(t, 8, 8))
		}
	}))
	defer redirector.Close()
	client := redirector.Client()
	client.CheckRedirect = safeRedirect
	fetcher := newTestFetcher(client, 2*time.Second)
	if _, err := fetcher.Fetch(context.Background(), redirector.URL+"/to-http"); err == nil {
		t.Fatal("redirect to HTTP accepted")
	}
	if _, err := fetcher.Fetch(context.Background(), redirector.URL+"/to-local?key=secret"); err != nil {
		t.Fatalf("redirect to same host failed: %v", err)
	}
	if referer, _ := targetReferer.Load().(string); strings.Contains(referer, "secret") {
		t.Fatalf("query secret leaked through Referer: %q", referer)
	}
}

func TestDefaultFetcherBlocksLoopbackTarget(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngForTest(t, 8, 8))
	}))
	defer server.Close()
	_, err := NewFetcher().Fetch(context.Background(), server.URL+"/image?key=secret")
	var public *ClientError
	if !errors.As(err, &public) || public.Status != http.StatusBadGateway {
		t.Fatalf("loopback target status=%v err=%v", public, err)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), server.URL) {
		t.Fatalf("blocked fetch leaked target: %v", err)
	}
}

func TestFetchRejectsTooManyRedirects(t *testing.T) {
	imageData := pngForTest(t, 8, 8)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/image" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(imageData)
			return
		}
		http.Redirect(w, r, "/next"+r.URL.Path, http.StatusFound)
	}))
	defer server.Close()
	client := server.Client()
	client.CheckRedirect = safeRedirect
	fetcher := newTestFetcher(client, 3*time.Second)
	_, err := fetcher.Fetch(context.Background(), server.URL+"/start")
	if err == nil {
		t.Fatal("four redirects were accepted")
	}
	var public *ClientError
	if !errors.As(err, &public) || public.Status != http.StatusBadGateway {
		t.Fatalf("redirect limit status=%v err=%v", public, err)
	}
}

func TestFetchRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(make([]byte, MaxBackgroundBytes+1))
	}))
	defer server.Close()
	client := server.Client()
	client.CheckRedirect = safeRedirect
	fetcher := newTestFetcher(client, 5*time.Second)
	if _, err := fetcher.Fetch(context.Background(), server.URL+"/large"); err == nil {
		t.Fatal("oversized response accepted")
	}
}
