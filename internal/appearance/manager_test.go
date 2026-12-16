package appearance

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testImage(t *testing.T, variant int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{R: byte(variant), G: byte(variant * 3), B: byte(variant * 7), A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "appearance")
	manager, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	return manager, dir
}

func mustApply(t *testing.T, manager *Manager, data []byte) State {
	t.Helper()
	state, err := manager.ApplyImage(data)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestApplyImagePersistsCurrentAndHistory(t *testing.T) {
	manager, dir := newTestManager(t)
	first := testImage(t, 1)
	state := mustApply(t, manager, first)
	if state.Mode != ModeImage || state.Current == nil || len(state.History) != 1 {
		t.Fatalf("unexpected state after apply: %+v", state)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(currentPath(*state.Current)))); err != nil {
		t.Fatalf("current file not found: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(historyPath(state.History[0])))); err != nil {
		t.Fatalf("history file not found: %v", err)
	}
	state = mustApply(t, manager, testImage(t, 2))
	if len(state.History) != 2 {
		t.Fatalf("history len=%d", len(state.History))
	}
	reloaded, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	again := reloaded.State()
	if again.Mode != ModeImage || again.Current == nil || again.Current.ID != state.Current.ID || len(again.History) != 2 {
		t.Fatalf("reloaded state differs: %+v", again)
	}
	record, data, err := reloaded.ReadCurrent()
	if err != nil || record.ID != state.Current.ID || !bytes.Equal(data, testImage(t, 2)) {
		t.Fatalf("current read failed: %v", err)
	}
}

func TestHistoryCapacityAndDeduplication(t *testing.T) {
	manager, _ := newTestManager(t)
	images := make([][]byte, 12)
	for i := range images {
		images[i] = testImage(t, i+1)
		mustApply(t, manager, images[i])
	}
	state := manager.State()
	if len(state.History) != MaxHistory {
		t.Fatalf("history len=%d", len(state.History))
	}
	if state.History[0].ID != contentID(images[11]) || state.History[9].ID != contentID(images[2]) {
		t.Fatalf("history was not trimmed to most recent entries")
	}
	for _, item := range state.History {
		if item.ID == contentID(images[0]) || item.ID == contentID(images[1]) {
			t.Fatalf("old history entry retained")
		}
	}
	count, err := os.ReadDir(filepath.Join(manager.dir, "backgrounds", "history"))
	if err != nil {
		t.Fatal(err)
	}
	if len(count) != MaxHistory {
		t.Fatalf("history files=%d, want %d", len(count), MaxHistory)
	}
	// 重复图片不增加条目，但会移动到最近位置。
	mustApply(t, manager, images[5])
	state = manager.State()
	if len(state.History) != MaxHistory || state.History[0].ID != contentID(images[5]) {
		t.Fatalf("duplicate image handling failed: len=%d top=%s", len(state.History), state.History[0].ID)
	}
}

func TestHistoryToggleKeepsCurrentAndReenablesWithoutOldEntries(t *testing.T) {
	manager, dir := newTestManager(t)
	mustApply(t, manager, testImage(t, 1))
	mustApply(t, manager, testImage(t, 2))
	disabled := false
	state, err := manager.Patch(Patch{HistoryEnabled: &disabled})
	if err != nil {
		t.Fatal(err)
	}
	if state.HistoryEnabled || len(state.History) != 0 || state.Current == nil {
		t.Fatalf("disabled history state unexpected: %+v", state)
	}
	if _, _, err := manager.ReadCurrent(); err != nil {
		t.Fatalf("current disappeared after disabling history: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "backgrounds", "history"))
	if len(entries) != 0 {
		t.Fatalf("history files=%d after disable", len(entries))
	}
	mustApply(t, manager, testImage(t, 3))
	state = manager.State()
	if len(state.History) != 0 || state.Current == nil {
		t.Fatalf("history off apply state unexpected: %+v", state)
	}
	enabled := true
	state, err = manager.Patch(Patch{HistoryEnabled: &enabled})
	if err != nil {
		t.Fatal(err)
	}
	if !state.HistoryEnabled || len(state.History) != 1 || state.History[0].ID != state.Current.ID {
		t.Fatalf("re-enabling did not add current: %+v", state)
	}
	if state.History[0].ID == contentID(testImage(t, 2)) {
		t.Fatalf("old history was restored")
	}
}

func TestDeleteCurrentHistoryEntryKeepsCurrent(t *testing.T) {
	manager, _ := newTestManager(t)
	mustApply(t, manager, testImage(t, 1))
	state := manager.State()
	id := state.History[0].ID
	state, err := manager.DeleteHistory(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.History) != 0 || state.Current == nil || state.Mode != ModeImage {
		t.Fatalf("delete history changed current: %+v", state)
	}
	if _, _, err := manager.ReadCurrent(); err != nil {
		t.Fatalf("current unavailable after history delete: %v", err)
	}
	if _, _, err := manager.ReadHistory(id); err == nil {
		t.Fatal("deleted history still readable")
	}
}

func TestApplyHistoryAndBrandSlots(t *testing.T) {
	manager, _ := newTestManager(t)
	first := testImage(t, 1)
	second := testImage(t, 2)
	mustApply(t, manager, first)
	mustApply(t, manager, second)
	state, err := manager.ApplyHistory(contentID(first))
	if err != nil {
		t.Fatal(err)
	}
	if state.Current == nil || state.Current.ID != contentID(first) || state.Mode != ModeImage || state.History[0].ID != contentID(first) {
		t.Fatalf("apply history failed: %+v", state)
	}
	logo := testImage(t, 3)
	state, err = manager.UploadBrand(SlotSiteLogo, logo)
	if err != nil {
		t.Fatal(err)
	}
	if state.Branding.SiteLogo == nil {
		t.Fatal("site logo not saved")
	}
	if _, data, err := manager.ReadBrand(SlotSiteLogo); err != nil || !bytes.Equal(data, logo) {
		t.Fatalf("read brand failed: %v", err)
	}
	if _, err := manager.UploadBrand("bad-slot", logo); err == nil {
		t.Fatal("invalid brand slot accepted")
	}
	state, err = manager.DeleteBrand(SlotSiteLogo)
	if err != nil {
		t.Fatal(err)
	}
	if state.Branding.SiteLogo != nil || len(state.History) != 2 || state.Current == nil {
		t.Fatalf("delete brand changed unrelated state: %+v", state)
	}
}

func TestResetPreservesHistoryAndRemovesDisplayAssets(t *testing.T) {
	manager, dir := newTestManager(t)
	url := "https://example.com/random"
	interval := 30
	mustApply(t, manager, testImage(t, 1))
	mustApply(t, manager, testImage(t, 2))
	if _, err := manager.Patch(Patch{APIURL: &url, IntervalSeconds: &interval}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.UploadBrand(SlotAppIcon, testImage(t, 3)); err != nil {
		t.Fatal(err)
	}
	state, err := manager.Reset()
	if err != nil {
		t.Fatal(err)
	}
	if state.Mode != ModeDefault || state.API.URL != "" || state.API.IntervalSeconds != DefaultCarouselInterval || state.Current != nil || state.Branding.AppIcon != nil {
		t.Fatalf("reset state unexpected: %+v", state)
	}
	if !state.HistoryEnabled || len(state.History) != 2 || state.History[0].ID != contentID(testImage(t, 2)) {
		t.Fatalf("reset changed history: %+v", state.History)
	}
	for _, item := range state.History {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(historyPath(item)))); err != nil {
			t.Fatalf("reset deleted history file: %v", err)
		}
	}
}

func TestPatchValidatesModesAndAPI(t *testing.T) {
	manager, _ := newTestManager(t)
	bad := "http://example.com/image"
	if _, err := manager.Patch(Patch{APIURL: &bad}); err == nil {
		t.Fatal("HTTP API address accepted")
	}
	carousel := ModeCarousel
	if _, err := manager.Patch(Patch{Mode: &carousel}); err == nil {
		t.Fatal("carousel without API address accepted")
	}
	imageMode := ModeImage
	if _, err := manager.Patch(Patch{Mode: &imageMode}); err == nil {
		t.Fatal("image mode without current accepted")
	}
	url := "https://example.com/random"
	state, err := manager.Patch(Patch{APIURL: &url, Mode: &carousel})
	if err != nil {
		t.Fatal(err)
	}
	if state.Mode != ModeCarousel || state.API.URL != url {
		t.Fatalf("carousel patch failed: %+v", state)
	}
	empty := ""
	if _, err := manager.Patch(Patch{APIURL: &empty}); err == nil {
		t.Fatal("clearing API while carousel active accepted")
	}
	fallback := ModeDefault
	if _, err := manager.Patch(Patch{APIURL: &empty, Mode: &fallback}); err != nil {
		t.Fatalf("clear API together with mode change failed: %v", err)
	}
	interval := 1
	if _, err := manager.Patch(Patch{IntervalSeconds: &interval}); err == nil {
		t.Fatal("out-of-range interval accepted")
	}
}

func TestStateCorruptionPreservesMediaAndQuarantines(t *testing.T) {
	manager, dir := newTestManager(t)
	mustApply(t, manager, testImage(t, 1))
	media := filepath.Join(dir, "backgrounds", "current")
	if err := os.WriteFile(filepath.Join(dir, stateFileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := NewManager(dir)
	if err == nil {
		t.Fatal("corrupt state did not report error")
	}
	if recovered.State().Mode != ModeDefault || recovered.State().Current != nil {
		t.Fatalf("corrupt state was not reset: %+v", recovered.State())
	}
	entries, err := os.ReadDir(media)
	if err != nil || len(entries) == 0 {
		t.Fatalf("corrupt state cleanup deleted media: err=%v entries=%d", err, len(entries))
	}
	stateFiles, _ := os.ReadDir(dir)
	quarantined := false
	for _, entry := range stateFiles {
		if strings.Contains(entry.Name(), ".corrupt-") {
			quarantined = true
		}
	}
	if !quarantined {
		t.Fatal("corrupt state was not quarantined")
	}
}

func TestMissingFilesAreDroppedOnReload(t *testing.T) {
	manager, dir := newTestManager(t)
	state := mustApply(t, manager, testImage(t, 1))
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(currentPath(*state.Current)))); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	state = reloaded.State()
	if state.Mode != ModeDefault || state.Current != nil {
		t.Fatalf("missing current not normalized: %+v", state)
	}
	if len(state.History) != 1 {
		t.Fatalf("history should survive missing current file: %+v", state.History)
	}
}

func TestApplyImageRollsBackFilesWhenStateSaveFails(t *testing.T) {
	manager, dir := newTestManager(t)
	if err := os.MkdirAll(filepath.Join(dir, stateFileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ApplyImage(testImage(t, 1)); err == nil {
		t.Fatal("state save directory did not cause failure")
	}
	if manager.State().Current != nil || manager.State().Mode != ModeDefault {
		t.Fatalf("failed apply changed memory state: %+v", manager.State())
	}
	entries, err := os.ReadDir(filepath.Join(dir, "backgrounds", "current"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed apply left asset files: %d", len(entries))
	}
}

func TestConcurrentApplicationsStayWithinLimits(t *testing.T) {
	manager, _ := newTestManager(t)
	var wait sync.WaitGroup
	for i := 0; i < 24; i++ {
		i := i
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, err := manager.ApplyImage(testImage(t, i+1)); err != nil {
				t.Errorf("apply failed: %v", err)
			}
		}()
	}
	wait.Wait()
	state := manager.State()
	if len(state.History) > MaxHistory || state.Current == nil || state.Mode != ModeImage {
		t.Fatalf("concurrent state invalid: %+v", state)
	}
	if _, _, err := manager.ReadCurrent(); err != nil {
		t.Fatalf("current missing after concurrent applies: %v", err)
	}
}

func TestInvalidIDsAndSlotsCannotReadFiles(t *testing.T) {
	manager, _ := newTestManager(t)
	mustApply(t, manager, testImage(t, 1))
	for _, id := range []string{"../state.json", "..%2Fstate.json", "", strings.Repeat("a", 32)} {
		if _, _, err := manager.ReadHistory(id); err == nil {
			t.Fatalf("history id %q unexpectedly resolved", id)
		}
	}
	if _, err := manager.UploadBrand("../../state.json", testImage(t, 2)); err == nil {
		t.Fatal("path-like brand slot accepted")
	}
	if _, _, err := manager.ReadBrand("../../state.json"); err == nil {
		t.Fatal("path-like brand slot resolved")
	}
}

func TestInMemoryManagerSupportsReading(t *testing.T) {
	manager, err := NewManager("")
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, manager, testImage(t, 1))
	if _, _, err := manager.ReadCurrent(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.ReadHistory("00000000000000000000000000000000"); err == nil {
		t.Fatal("missing memory history readable")
	}
}
