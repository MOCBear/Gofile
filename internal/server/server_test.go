package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gofile/internal/archive"
	"gofile/internal/fsstore"
	"gofile/internal/remote"
	"gofile/internal/secrets"
	"gofile/internal/settings"
	"gofile/internal/tasks"
	"gofile/web"
)

type testEnvironment struct {
	server  *httptest.Server
	root    string
	tasks   *tasks.Manager
	handler *Server
}

func newTestEnvironment(t *testing.T, token string) *testEnvironment {
	t.Helper()
	root := t.TempDir()
	store, err := fsstore.New(root)
	if err != nil {
		t.Fatal(err)
	}
	zipper, err := archive.New("7zz")
	if err != nil {
		t.Skip("7zz not installed")
	}
	manager := tasks.NewManager()
	handler := New(store, zipper, remote.NewManager(), manager, token, web.FS())
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &testEnvironment{server: server, root: root, tasks: manager, handler: handler}
}

func (e *testEnvironment) request(t *testing.T, method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		switch value := body.(type) {
		case []byte:
			reader = bytes.NewReader(value)
		case string:
			reader = strings.NewReader(value)
		default:
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(data)
			headers = copyHeader(headers)
			headers["Content-Type"] = "application/json"
		}
	}
	req, err := http.NewRequest(method, e.server.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		if strings.EqualFold(key, "Host") {
			req.Host = value
			continue
		}
		req.Header.Set(key, value)
	}
	if method != http.MethodGet && method != http.MethodHead && req.Header.Get("Authorization") == "" && req.Header.Get(requestHeader) == "" {
		req.Header.Set(requestHeader, "1")
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return response, data
}

func copyHeader(input map[string]string) map[string]string {
	output := make(map[string]string)
	for key, value := range input {
		output[key] = value
	}
	return output
}

func TestRESTFileLifecycleAndRange(t *testing.T) {
	env := newTestEnvironment(t, "")
	response, body := env.request(t, http.MethodPost, "/api/operation", map[string]any{"action": "mkdir", "path": "文档"}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("mkdir status=%d body=%s", response.StatusCode, body)
	}
	response, body = env.request(t, http.MethodPut, "/api/file?path=文档/说明.md", "0123456789", nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("write status=%d body=%s", response.StatusCode, body)
	}
	response, body = env.request(t, http.MethodGet, "/api/list?path=文档", nil, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "说明.md") {
		t.Fatalf("list status=%d body=%s", response.StatusCode, body)
	}
	req, _ := http.NewRequest(http.MethodGet, env.server.URL+"/api/file?path=文档/说明.md", nil)
	req.Header.Set("Range", "bytes=2-5")
	rangeResponse, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rangeBody, _ := io.ReadAll(rangeResponse.Body)
	rangeResponse.Body.Close()
	if rangeResponse.StatusCode != http.StatusPartialContent || string(rangeBody) != "2345" {
		t.Fatalf("range status=%d body=%q", rangeResponse.StatusCode, rangeBody)
	}
	response, body = env.request(t, http.MethodPost, "/api/operation", map[string]any{"action": "rename", "from": "文档/说明.md", "to": "文档/ renamed.md"}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("rename status=%d body=%s", response.StatusCode, body)
	}
	response, body = env.request(t, http.MethodPost, "/api/operation", map[string]any{"action": "copy", "paths": []string{"文档/ renamed.md"}, "destination": "", "conflict": "rename"}, nil)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("copy status=%d body=%s", response.StatusCode, body)
	}
	var result map[string]string
	_ = json.Unmarshal(body, &result)
	waitForTask(t, env, result["taskID"])
	if _, err := os.Stat(filepath.Join(env.root, " renamed.md")); err != nil {
		t.Fatal(err)
	}
	response, body = env.request(t, http.MethodDelete, "/api/file?path=文档/%20renamed.md", nil, nil)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", response.StatusCode, body)
	}
}

func TestRESTArchiveAndDownload(t *testing.T) {
	env := newTestEnvironment(t, "")
	if err := os.WriteFile(filepath.Join(env.root, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.root, "b.txt"), []byte("beta"), 0o644); err != nil {
		t.Fatal(err)
	}
	response, body := env.request(t, http.MethodPost, "/api/archive/compress", map[string]any{"paths": []string{"a.txt", "b.txt"}, "destination": "bundle.zip", "format": "zip"}, nil)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("compress status=%d body=%s", response.StatusCode, body)
	}
	var task map[string]string
	_ = json.Unmarshal(body, &task)
	waitForTask(t, env, task["taskID"])
	response, body = env.request(t, http.MethodGet, "/api/iso/list?path=bundle.zip", nil, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "a.txt") {
		t.Fatalf("list archive status=%d body=%s", response.StatusCode, body)
	}
	response, body = env.request(t, http.MethodPost, "/api/archive/extract", map[string]any{"path": "bundle.zip", "destination": "unpacked"}, nil)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("extract status=%d body=%s", response.StatusCode, body)
	}
	_ = json.Unmarshal(body, &task)
	waitForTask(t, env, task["taskID"])
	data, err := os.ReadFile(filepath.Join(env.root, "unpacked", "a.txt"))
	if err != nil || string(data) != "alpha" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	response, body = env.request(t, http.MethodPost, "/api/download", map[string]any{"paths": []string{"a.txt", "b.txt"}}, nil)
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/zip" || len(body) == 0 {
		t.Fatalf("download status=%d type=%s body=%s", response.StatusCode, response.Header.Get("Content-Type"), body)
	}
}

func TestISOHTMLIsServedAsPlainText(t *testing.T) {
	env := newTestEnvironment(t, "")
	html := `<script>document.title='compromised'</script><h1>proof</h1>`
	if err := os.WriteFile(filepath.Join(env.root, "proof.html"), []byte(html), 0o644); err != nil {
		t.Fatal(err)
	}
	response, body := env.request(t, http.MethodPost, "/api/archive/compress", map[string]any{"paths": []string{"proof.html"}, "destination": "proof.zip", "format": "zip"}, nil)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("compress status=%d body=%s", response.StatusCode, body)
	}
	var task map[string]string
	_ = json.Unmarshal(body, &task)
	waitForTask(t, env, task["taskID"])
	response, body = env.request(t, http.MethodGet, "/api/iso/file?path=proof.zip&entry=proof.html", nil, nil)
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/plain") || string(body) != html {
		t.Fatalf("ISO active content status=%d type=%s body=%s", response.StatusCode, response.Header.Get("Content-Type"), body)
	}
	if !strings.Contains(response.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatal("ISO response is missing sandbox CSP")
	}
}

func TestRESTCreateRemoteDownload(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("remote download"))
	}))
	defer source.Close()
	env := newTestEnvironment(t, "")
	response, body := env.request(t, http.MethodPost, "/api/downloads", map[string]any{"url": source.URL + "/file.bin", "destination": "", "name": "saved.bin"}, nil)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("download create status=%d body=%s", response.StatusCode, body)
	}
	var task map[string]string
	_ = json.Unmarshal(body, &task)
	waitForTask(t, env, task["taskID"])
	data, err := os.ReadFile(filepath.Join(env.root, "saved.bin"))
	if err != nil || string(data) != "remote download" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	response, _ = env.request(t, http.MethodPost, "/api/downloads", map[string]any{"url": "file:///etc/passwd", "destination": ""}, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unsupported download scheme status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodPost, "/api/downloads", map[string]any{"url": "magnet:?dn=missing", "destination": ""}, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid magnet status=%d", response.StatusCode)
	}
	for _, segments := range []int{0, -1, 9} {
		response, _ = env.request(t, http.MethodPost, "/api/downloads", map[string]any{"url": source.URL + "/file.bin", "segments": segments}, nil)
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("segments=%v status=%d", segments, response.StatusCode)
		}
	}
	response, _ = env.request(t, http.MethodPost, "/api/downloads", map[string]any{"url": source.URL + "/file.bin", "network": map[string]any{"mode": "manual", "proxyUrl": "file:///tmp/proxy"}}, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid proxy status=%d", response.StatusCode)
	}
}

func TestRESTDownloadSubscriptionAndCoreGate(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("proxies:\n  - name: local\n    type: socks5\n    server: 127.0.0.1\n    port: 1080\n"))
	}))
	defer source.Close()
	env := newTestEnvironment(t, "")
	response, body := env.request(t, http.MethodPost, "/api/downloads/subscriptions", map[string]any{"url": source.URL}, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "local") {
		t.Fatalf("subscription status=%d body=%s", response.StatusCode, body)
	}
	values := settings.Defaults()
	values.FullSubscriptionCore = true
	response, _ = env.request(t, http.MethodPut, "/api/settings", values, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("core gate status=%d", response.StatusCode)
	}
	response, body = env.request(t, http.MethodGet, "/api/downloads/core", nil, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "installed") {
		t.Fatalf("core status=%d body=%s", response.StatusCode, body)
	}
}

func TestRESTGlobalFuzzySearch(t *testing.T) {
	env := newTestEnvironment(t, "")
	if err := os.Mkdir(filepath.Join(env.root, "GoFile"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.root, "GoFile", "README.md"), []byte("readme"), 0o644); err != nil {
		t.Fatal(err)
	}
	response, body := env.request(t, http.MethodGet, "/api/search/global?q=gfr", nil, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), `"path":"GoFile/README.md"`) || !strings.Contains(string(body), `"complete":true`) {
		t.Fatalf("global search status=%d body=%s", response.StatusCode, body)
	}
	response, _ = env.request(t, http.MethodGet, "/api/search/global?q="+strings.Repeat("x", 257), nil, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("long global query status=%d", response.StatusCode)
	}
}

func TestMySQLConcurrencyLimit(t *testing.T) {
	env := newTestEnvironment(t, "")
	env.handler.mysqlOps <- struct{}{}
	env.handler.mysqlOps <- struct{}{}
	response, _ := env.request(t, http.MethodGet, "/api/mysql/connections", nil, nil)
	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("MySQL saturated status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodGet, "/api/health", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unrelated endpoint was blocked: %d", response.StatusCode)
	}
	<-env.handler.mysqlOps
	<-env.handler.mysqlOps
	response, _ = env.request(t, http.MethodGet, "/api/mysql/connections", nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("MySQL request after release status=%d", response.StatusCode)
	}
}

func TestSecurityAndEmbeddedUI(t *testing.T) {
	env := newTestEnvironment(t, "")
	response, _ := env.request(t, http.MethodGet, "/api/list?path=../outside", nil, nil)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("traversal status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodGet, "/api/list", nil, map[string]string{"Origin": "https://evil.example"})
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("origin status=%d", response.StatusCode)
	}
	response, body := env.request(t, http.MethodGet, "/", nil, nil)
	if response.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("GoFile")) {
		t.Fatalf("embedded UI status=%d", response.StatusCode)
	}
	secure := newTestEnvironment(t, "secret-token")
	response, _ = secure.request(t, http.MethodGet, "/api/list", nil, nil)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d", response.StatusCode)
	}
	response, _ = secure.request(t, http.MethodGet, "/api/list", nil, map[string]string{"Authorization": "Bearer secret-token"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authorized status=%d", response.StatusCode)
	}
}

func waitForTask(t *testing.T, env *testEnvironment, id string) {
	t.Helper()
	if id == "" {
		t.Fatal("missing task ID")
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		task, ok := env.tasks.Get(id)
		if !ok {
			t.Fatal("task not found")
		}
		if task.Status == tasks.Succeeded {
			return
		}
		if task.Status == tasks.Failed || task.Status == tasks.Cancelled {
			t.Fatalf("task failed: %s", task.Error)
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal(context.DeadlineExceeded)
}

func TestRequestSecurityBoundaries(t *testing.T) {
	env := newTestEnvironment(t, "")
	response, _ := env.request(t, http.MethodGet, "/api/list", nil, map[string]string{"Host": "evil.example", "Origin": "http://evil.example"})
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("malicious host status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodGet, "/api/list", nil, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site metadata status=%d", response.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPost, env.server.URL+"/api/operation", strings.NewReader(`{"action":"mkdir","path":"blocked"}`))
	req.Header.Set("Content-Type", "application/json")
	raw, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw.Body.Close()
	if raw.StatusCode != http.StatusForbidden {
		t.Fatalf("missing request header status=%d", raw.StatusCode)
	}
	response, _ = env.request(t, http.MethodPost, "/api/operation", `{"action":"mkdir","path":"bad"} {"extra":true}`, map[string]string{"Content-Type": "application/json"})
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("trailing JSON status=%d", response.StatusCode)
	}
	response, body := env.request(t, http.MethodGet, "/", nil, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(response.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("CSP status=%d body=%s", response.StatusCode, body)
	}
}

func TestErrorsDoNotExposeLocalPaths(t *testing.T) {
	env := newTestEnvironment(t, "")
	response, body := env.request(t, http.MethodPut, "/api/file?path=missing/file.txt", "data", nil)
	if response.StatusCode == http.StatusOK || strings.Contains(string(body), env.root) {
		t.Fatalf("path leaked: status=%d body=%s", response.StatusCode, body)
	}
}

func TestUploadSizeLimitLeavesNoPartialFile(t *testing.T) {
	root := t.TempDir()
	store, err := fsstore.New(root)
	if err != nil {
		t.Fatal(err)
	}
	zipper, err := archive.New("7zz")
	if err != nil {
		t.Skip("7zz not installed")
	}
	handler := NewWithOptions(store, zipper, remote.NewManager(), tasks.NewManager(), web.FS(), Options{MaxUploadBytes: 4})
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()
	env := &testEnvironment{server: httpServer, root: root}
	response, _ := env.request(t, http.MethodPut, "/api/file?path=limited.txt", "12345", nil)
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("upload limit status=%d", response.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(root, "limited.txt")); !os.IsNotExist(err) {
		t.Fatalf("partial upload remains: %v", err)
	}
}

func TestArchiveContentTypePreventsActiveContent(t *testing.T) {
	for _, name := range []string{"proof.html", "image.svg", "script.js", "feed.xml"} {
		contentType, disposition := archiveContentType(name)
		if !strings.HasPrefix(contentType, "text/plain") || disposition != "inline" {
			t.Fatalf("unsafe active content handling for %s: %s %s", name, contentType, disposition)
		}
	}
	contentType, disposition := archiveContentType("unknown.bin")
	if contentType != "application/octet-stream" || disposition != "attachment" {
		t.Fatalf("unknown content handling: %s %s", contentType, disposition)
	}
	contentType, _ = archiveContentType("photo.png")
	if contentType != "image/png" {
		t.Fatalf("safe image handling: %s", contentType)
	}
}

func TestContentDisposition(t *testing.T) {
	value := contentDisposition("attachment", "中文 \"file\".txt")
	if !strings.Contains(value, "filename*=UTF-8''") || !strings.Contains(value, "%E4%B8%AD") {
		t.Fatal(fmt.Sprintf("invalid disposition %q", value))
	}
}

func TestRemoteProfileSaveReconnectAndRemove(t *testing.T) {
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><multistatus xmlns="DAV:"/>`))
	}))
	defer source.Close()
	env := newTestEnvironment(t, "")
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	handler := NewWithOptions(env.handler.store, env.handler.archive, env.handler.remotes, env.tasks, web.FS(), Options{SettingsPath: settingsPath})
	handler.secrets = secrets.NewService(secrets.NewMemoryBackend(), func() bool { return true })
	profileServer := httptest.NewServer(handler)
	defer profileServer.Close()
	env = &testEnvironment{server: profileServer, root: env.root, tasks: env.tasks, handler: handler}
	response, body := env.request(t, http.MethodPost, "/api/remotes", map[string]any{"protocol": "webdav", "address": source.URL, "username": "test", "password": "top-secret"}, nil)
	if response.StatusCode != http.StatusCreated || !strings.Contains(string(body), `"credentialStorage":"keyring"`) {
		t.Fatalf("save status=%d body=%s", response.StatusCode, body)
	}
	var remoteInfo struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &remoteInfo)
	data, err := os.ReadFile(filepath.Join(filepath.Dir(settingsPath), "profiles.json"))
	if err != nil || strings.Contains(string(data), "top-secret") {
		t.Fatalf("profile contains secret or cannot be read: %s err=%v", data, err)
	}
	response, _ = env.request(t, http.MethodDelete, "/api/remotes/"+remoteInfo.ID, nil, nil)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("disconnect status=%d", response.StatusCode)
	}
	response, body = env.request(t, http.MethodGet, "/api/remotes", nil, nil)
	if !strings.Contains(string(body), `"connected":false`) {
		t.Fatalf("pending profile missing: %s", body)
	}
	response, body = env.request(t, http.MethodPost, "/api/profiles/remote/"+remoteInfo.ID+"/reconnect", map[string]any{}, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), `"connected":true`) {
		t.Fatalf("reconnect status=%d body=%s", response.StatusCode, body)
	}
	response, _ = env.request(t, http.MethodDelete, "/api/profiles/remote/"+remoteInfo.ID, nil, nil)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("remove status=%d", response.StatusCode)
	}
	response, body = env.request(t, http.MethodGet, "/api/remotes", nil, nil)
	if strings.Contains(string(body), remoteInfo.ID) {
		t.Fatalf("profile remained after removal: %s", body)
	}
}
