package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"gofile/internal/appearance"
	"gofile/internal/archive"
	"gofile/internal/fsstore"
	"gofile/internal/remote"
	"gofile/internal/tasks"
	"gofile/web"
)

type appearanceTestState struct {
	Mode string `json:"mode"`
	API  struct {
		URL             string `json:"url"`
		IntervalSeconds int    `json:"intervalSeconds"`
		Autoplay        bool   `json:"autoplay"`
	} `json:"api"`
	HistoryEnabled bool `json:"historyEnabled"`
	Current        *struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	} `json:"current"`
	History []struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	} `json:"history"`
	Branding struct {
		SiteLogo *struct {
			URL string `json:"url"`
		} `json:"siteLogo"`
		AppIcon *struct {
			URL string `json:"url"`
		} `json:"appIcon"`
	} `json:"branding"`
	Limits struct {
		History         int `json:"history"`
		BackgroundBytes int `json:"backgroundBytes"`
		BrandBytes      int `json:"brandBytes"`
	} `json:"limits"`
}

type fakeBackgroundFetcher struct {
	apiURL string
	image  appearance.Image
	err    error
}

func (f *fakeBackgroundFetcher) Fetch(_ context.Context, apiURL string) (appearance.Image, error) {
	f.apiURL = apiURL
	return f.image, f.err
}

func appearancePNG(t *testing.T, shade byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 20, 20))
	img.Set(0, 0, color.RGBA{R: shade, G: 20, B: 30, A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func newAppearanceTestEnvironment(t *testing.T, token string) *testEnvironment {
	t.Helper()
	root := t.TempDir()
	store, err := fsstore.New(root)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(store, &archive.SevenZip{}, remote.NewManager(), tasks.NewManager(), web.FS(), Options{Token: token, AppearanceDir: t.TempDir()})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return &testEnvironment{server: server, root: root, tasks: handler.tasks, handler: handler}
}

func decodeAppearanceState(t *testing.T, body []byte) appearanceTestState {
	t.Helper()
	var state appearanceTestState
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("invalid appearance response: %v body=%s", err, body)
	}
	return state
}

func TestAppearanceBackgroundRulesAndBranding(t *testing.T) {
	env := newAppearanceTestEnvironment(t, "")
	response, body := env.request(t, http.MethodGet, "/api/appearance", nil, nil)
	if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("initial appearance status=%d cache=%q", response.StatusCode, response.Header.Get("Cache-Control"))
	}
	state := decodeAppearanceState(t, body)
	if state.Mode != appearance.ModeDefault || !state.HistoryEnabled || state.Limits.History != appearance.MaxHistory {
		t.Fatalf("unexpected initial state: %+v", state)
	}
	response, _ = env.request(t, http.MethodPatch, "/api/appearance", map[string]any{"apiUrl": "http://example.com/image"}, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid API address status=%d", response.StatusCode)
	}
	response, body = env.request(t, http.MethodPut, "/api/appearance/backgrounds/current", appearancePNG(t, 1), map[string]string{"Content-Type": "image/png"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("raw image upload status=%d body=%s", response.StatusCode, body)
	}
	response, body = env.request(t, http.MethodPut, "/api/appearance/backgrounds/current", appearancePNG(t, 2), map[string]string{"Content-Type": "image/png"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("second upload status=%d body=%s", response.StatusCode, body)
	}
	state = decodeAppearanceState(t, body)
	if state.Mode != appearance.ModeImage || state.Current == nil || len(state.History) != 2 {
		t.Fatalf("state after uploads: %+v", state)
	}
	currentID := state.Current.ID
	response, body = env.request(t, http.MethodGet, state.Current.URL, nil, nil)
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != appearance.ContentPNG || !bytes.Equal(body, appearancePNG(t, 2)) {
		t.Fatalf("current image response status=%d type=%q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	historyURL := state.History[1].URL
	response, body = env.request(t, http.MethodPost, historyURL+"/apply", map[string]any{}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("apply history status=%d body=%s", response.StatusCode, body)
	}
	state = decodeAppearanceState(t, body)
	if state.Current == nil || state.Current.ID == currentID || len(state.History) != 2 {
		t.Fatalf("history apply did not switch current: %+v", state)
	}
	response, body = env.request(t, http.MethodDelete, "/api/appearance/backgrounds/history/"+state.Current.ID, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("delete current history status=%d body=%s", response.StatusCode, body)
	}
	state = decodeAppearanceState(t, body)
	if state.Current == nil || len(state.History) != 1 {
		t.Fatalf("delete history removed current: %+v", state)
	}
	response, _ = env.request(t, http.MethodPatch, "/api/appearance", map[string]any{"historyEnabled": false}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("disable history status=%d", response.StatusCode)
	}
	response, body = env.request(t, http.MethodGet, "/api/appearance", nil, nil)
	state = decodeAppearanceState(t, body)
	if state.HistoryEnabled || len(state.History) != 0 || state.Current == nil {
		t.Fatalf("history disable state: %+v", state)
	}
	logo := appearancePNG(t, 5)
	response, body = env.request(t, http.MethodPut, "/api/appearance/branding/site-logo", logo, map[string]string{"Content-Type": "image/png"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("brand upload status=%d body=%s", response.StatusCode, body)
	}
	state = decodeAppearanceState(t, body)
	if state.Branding.SiteLogo == nil {
		t.Fatal("site logo not returned")
	}
	response, body = env.request(t, http.MethodGet, state.Branding.SiteLogo.URL, nil, nil)
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, logo) {
		t.Fatalf("read brand status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodDelete, state.Branding.SiteLogo.URL, nil, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("delete brand status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodPut, "/api/appearance/branding/site-logo", []byte("not an image"), map[string]string{"Content-Type": "text/plain"})
	if response.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("invalid brand status=%d", response.StatusCode)
	}
}

func TestAppearanceFetchUsesConfiguredAPI(t *testing.T) {
	env := newAppearanceTestEnvironment(t, "")
	fetched := appearancePNG(t, 9)
	fake := &fakeBackgroundFetcher{image: appearance.Image{Data: fetched, ContentType: appearance.ContentPNG}}
	env.handler.appearanceFetcher = fake
	response, _ := env.request(t, http.MethodPost, "/api/appearance/backgrounds/fetch", map[string]any{}, nil)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("fetch without API status=%d", response.StatusCode)
	}
	apiURL := "https://example.com/wallpaper"
	response, body := env.request(t, http.MethodPatch, "/api/appearance", map[string]any{"apiUrl": apiURL, "mode": "carousel"}, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("enable carousel status=%d body=%s", response.StatusCode, body)
	}
	state := decodeAppearanceState(t, body)
	if state.Mode != appearance.ModeCarousel {
		t.Fatalf("carousel mode not set: %+v", state)
	}
	response, body = env.request(t, http.MethodPost, "/api/appearance/backgrounds/fetch", map[string]any{}, nil)
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, fetched) || response.Header.Get("Content-Type") != appearance.ContentPNG {
		t.Fatalf("fetch status=%d type=%q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	if response.Header.Get("Cache-Control") != "no-store" || fake.apiURL != apiURL {
		t.Fatalf("fetch cache=%q apiURL=%q", response.Header.Get("Cache-Control"), fake.apiURL)
	}
	response, body = env.request(t, http.MethodGet, "/api/appearance", nil, nil)
	state = decodeAppearanceState(t, body)
	if len(state.History) != 0 || state.Current != nil {
		t.Fatalf("fetched image was persisted: %+v", state)
	}
	fake.err = &appearance.ClientError{Status: http.StatusBadGateway, Message: "模拟上游失败"}
	response, body = env.request(t, http.MethodPost, "/api/appearance/backgrounds/fetch", map[string]any{}, nil)
	if response.StatusCode != http.StatusBadGateway || !bytes.Contains(body, []byte("模拟上游失败")) {
		t.Fatalf("upstream failure status=%d body=%s", response.StatusCode, body)
	}
}

func TestAppearanceResetPreservesHistoryAndAssetsRequireToken(t *testing.T) {
	env := newAppearanceTestEnvironment(t, "secret-token")
	auth := map[string]string{"Authorization": "Bearer secret-token", "X-GoFile-Request": "1"}
	response, _ := env.request(t, http.MethodGet, "/api/appearance", nil, nil)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated appearance status=%d", response.StatusCode)
	}
	response, body := env.request(t, http.MethodPut, "/api/appearance/backgrounds/current", appearancePNG(t, 1), map[string]string{"Content-Type": "image/png", "Authorization": "Bearer secret-token", "X-GoFile-Request": "1"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authorized upload status=%d body=%s", response.StatusCode, body)
	}
	state := decodeAppearanceState(t, body)
	if state.Current == nil || len(state.History) != 1 {
		t.Fatalf("authorized state unexpected: %+v", state)
	}
	response, _ = env.request(t, http.MethodGet, state.Current.URL, nil, nil)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated image status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodGet, state.Current.URL, nil, auth)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authenticated image status=%d", response.StatusCode)
	}
	response, body = env.request(t, http.MethodPatch, "/api/appearance", map[string]any{"apiUrl": "https://example.com/image", "mode": "carousel"}, auth)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authorized patch status=%d body=%s", response.StatusCode, body)
	}
	response, body = env.request(t, http.MethodPut, "/api/appearance/branding/app-icon", appearancePNG(t, 3), map[string]string{"Content-Type": "image/png", "Authorization": "Bearer secret-token", "X-GoFile-Request": "1"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authorized brand upload status=%d", response.StatusCode)
	}
	response, body = env.request(t, http.MethodPost, "/api/appearance/reset", map[string]any{}, auth)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("reset status=%d body=%s", response.StatusCode, body)
	}
	state = decodeAppearanceState(t, body)
	if state.Mode != appearance.ModeDefault || state.Current != nil || state.API.URL != "" || state.Branding.AppIcon != nil {
		t.Fatalf("reset did not restore display defaults: %+v", state)
	}
	if len(state.History) != 1 {
		t.Fatalf("reset removed history: %+v", state)
	}
	response, _ = env.request(t, http.MethodGet, state.History[0].URL, nil, auth)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("history unavailable after reset: %d", response.StatusCode)
	}
}

func TestAppearanceUploadLimits(t *testing.T) {
	env := newAppearanceTestEnvironment(t, "")
	response, _ := env.request(t, http.MethodPut, "/api/appearance/backgrounds/current", bytes.Repeat([]byte{0}, appearance.MaxBackgroundBytes+1), map[string]string{"Content-Type": "image/png"})
	if response.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodPut, "/api/appearance/backgrounds/current", []byte("plain text"), map[string]string{"Content-Type": "image/png"})
	if response.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("plain upload status=%d", response.StatusCode)
	}
	response, _ = env.request(t, http.MethodPut, "/api/appearance/backgrounds/current", appearancePNG(t, 1), map[string]string{"Content-Type": "application/json"})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("raw upload was incorrectly constrained by JSON middleware: %d", response.StatusCode)
	}
}
