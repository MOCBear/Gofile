package fsstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	store, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

func TestStoreFileLifecycle(t *testing.T) {
	store, _ := newTestStore(t)
	rootEntry, err := store.Stat("")
	if err != nil || !rootEntry.Directory {
		t.Fatalf("root stat entry=%#v err=%v", rootEntry, err)
	}
	if err := store.Mkdir("资料"); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateFile("资料/说明.md"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("资料/说明.md", strings.NewReader("你好 GoFile"), true); err != nil {
		t.Fatal(err)
	}
	entries, err := store.List(context.Background(), "资料")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name != "说明.md" || entries[0].Size != int64(len("你好 GoFile")) {
		t.Fatalf("unexpected entries: %#v", entries)
	}
	file, _, err := store.Open("资料/说明.md")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(file)
	file.Close()
	if string(data) != "你好 GoFile" {
		t.Fatalf("unexpected content %q", data)
	}
	if err := store.Rename("资料/说明.md", "资料/新说明.md"); err != nil {
		t.Fatal(err)
	}
	results, err := store.Search(context.Background(), "", "新说明", 10)
	if err != nil || len(results) != 1 {
		t.Fatalf("search results=%v err=%v", results, err)
	}
	if err := store.Delete([]string{"资料"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stat("资料"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
}

func TestStoreRejectsTraversalAndSymlinkEscape(t *testing.T) {
	store, root := newTestStore(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../secret.txt", "/etc/passwd", "a/../../secret.txt", "C:/secret.txt"} {
		if _, err := store.Resolve(name, true); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Resolve(%q) error=%v", name, err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skip(err)
	}
	if _, err := store.Resolve("escape/secret.txt", true); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("symlink escape error=%v", err)
	}
	if err := store.Write("escape/new.txt", strings.NewReader("bad"), false); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("symlink write error=%v", err)
	}
}

func TestStoreTransferAndConflict(t *testing.T) {
	store, root := newTestStore(t)
	if err := store.Mkdir("source"); err != nil {
		t.Fatal(err)
	}
	if err := store.Mkdir("target"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("source/a.txt", strings.NewReader("one"), false); err != nil {
		t.Fatal(err)
	}
	progress := 0
	if err := store.Transfer(context.Background(), []string{"source/a.txt"}, "target", "rename", false, func(value int) { progress = value }); err != nil {
		t.Fatal(err)
	}
	if progress != 1 {
		t.Fatalf("progress=%d", progress)
	}
	if err := store.Transfer(context.Background(), []string{"source/a.txt"}, "target", "rename", false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "target", "a 副本.txt")); err != nil {
		t.Fatal(err)
	}
	if err := store.Transfer(context.Background(), []string{"source/a.txt"}, "target", "error", false, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	if err := store.Transfer(context.Background(), []string{"source/a.txt"}, "target", "rename", true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "source", "a.txt")); !os.IsNotExist(err) {
		t.Fatalf("source still exists: %v", err)
	}
}

func TestStoreCurrentDirectoryFuzzySearch(t *testing.T) {
	store, _ := newTestStore(t)
	if err := store.Mkdir("GoFile"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("GoFile/README.md", strings.NewReader("readme"), false); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("GoFile/中文说明.txt", strings.NewReader("中文"), false); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"", "GoFile"} {
		results, err := store.Search(context.Background(), rel, "gfr", 10)
		if err != nil || len(results) != 1 || results[0].Path != "GoFile/README.md" {
			t.Fatalf("fuzzy search rel=%q results=%#v err=%v", rel, results, err)
		}
	}
	results, err := store.Search(context.Background(), "GoFile", "中文", 10)
	if err != nil || len(results) != 1 || results[0].Path != "GoFile/中文说明.txt" {
		t.Fatalf("Chinese fuzzy results=%#v err=%v", results, err)
	}
}

func TestStoreGlobalFuzzySearch(t *testing.T) {
	store, _ := newTestStore(t)
	if err := store.Mkdir("GoFile"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("GoFile/README.md", strings.NewReader("readme"), false); err != nil {
		t.Fatal(err)
	}
	var final FuzzyBatch
	if err := store.GlobalSearch(context.Background(), "gfr", 100, func(batch FuzzyBatch) error {
		if batch.Complete {
			final = batch
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(final.Entries) != 1 || final.Entries[0].Path != "GoFile/README.md" {
		t.Fatalf("unexpected fuzzy results: %#v", final.Entries)
	}
	if score, ok := FuzzyScore("读我", "读我.txt", "文档/读我.txt"); !ok || score <= 0 {
		t.Fatalf("Chinese fuzzy match failed: score=%d ok=%v", score, ok)
	}
}

func TestStoreListPagination(t *testing.T) {
	store, _ := newTestStore(t)
	for i := 0; i < 1200; i++ {
		if err := store.CreateFile(fmt.Sprintf("file-%04d.txt", i)); err != nil {
			t.Fatal(err)
		}
	}
	seen := make(map[string]bool)
	cursor := ""
	pages := 0
	for {
		entries, next, err := store.ListPage(context.Background(), "", cursor, 500)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, entry := range entries {
			if seen[entry.Path] {
				t.Fatalf("duplicate paginated entry %q", entry.Path)
			}
			seen[entry.Path] = true
		}
		if next == "" {
			break
		}
		cursor = next
		if pages > 10 {
			t.Fatal("pagination did not terminate")
		}
	}
	if len(seen) != 1200 {
		t.Fatalf("paginated entries=%d", len(seen))
	}
}

func TestStoreDeleteRemovesLinkNotTarget(t *testing.T) {
	store, root := newTestStore(t)
	if err := store.Write("target.txt", strings.NewReader("keep"), false); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "target.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Skip(err)
	}
	if err := store.Delete([]string{"link.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "target.txt")); err != nil {
		t.Fatalf("link target was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "link.txt")); !os.IsNotExist(err) {
		t.Fatalf("link still exists: %v", err)
	}
}

func TestStoreRejectsRootRenameAndSelfCopy(t *testing.T) {
	store, _ := newTestStore(t)
	if err := store.Mkdir("folder"); err != nil {
		t.Fatal(err)
	}
	if err := store.Rename("", "other"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("root rename error=%v", err)
	}
	if err := store.Transfer(context.Background(), []string{"folder"}, "folder", "rename", false, nil); err == nil {
		t.Fatal("expected self copy to fail")
	}
}

func TestStoreOverwriteSelfPreservesSource(t *testing.T) {
	store, root := newTestStore(t)
	if err := store.Write("source.txt", strings.NewReader("original"), false); err != nil {
		t.Fatal(err)
	}
	if err := store.Transfer(context.Background(), []string{"source.txt"}, "", "overwrite", false, nil); err == nil {
		t.Fatal("expected self overwrite to fail")
	}
	data, err := os.ReadFile(filepath.Join(root, "source.txt"))
	if err != nil || string(data) != "original" {
		t.Fatalf("source was changed: data=%q err=%v", data, err)
	}
}

func TestStoreCancelledOverwritePreservesTarget(t *testing.T) {
	store, root := newTestStore(t)
	if err := store.Mkdir("target"); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("source.txt", strings.NewReader("new"), false); err != nil {
		t.Fatal(err)
	}
	if err := store.Write("target/source.txt", strings.NewReader("old"), false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.Transfer(ctx, []string{"source.txt"}, "target", "overwrite", false, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "target", "source.txt"))
	if err != nil || string(data) != "old" {
		t.Fatalf("target was changed: data=%q err=%v", data, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "target"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "source.txt" {
		t.Fatalf("temporary files remain: %#v", entries)
	}
}

func TestStoreSymlinkSwapNeverWritesOutside(t *testing.T) {
	store, root := newTestStore(t)
	outside := t.TempDir()
	inside := filepath.Join(root, "inside")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(inside, link); err != nil {
		t.Skip(err)
	}
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		for i := 0; i < 200; i++ {
			target := inside
			if i%2 == 1 {
				target = outside
			}
			next := filepath.Join(root, "next-link")
			_ = os.Remove(next)
			if err := os.Symlink(target, next); err != nil {
				continue
			}
			_ = os.Rename(next, link)
		}
	}()
	for i := 0; i < 200; i++ {
		_ = store.Write("link/sentinel.txt", strings.NewReader("safe"), true)
	}
	wait.Wait()
	if _, err := os.Lstat(filepath.Join(outside, "sentinel.txt")); !os.IsNotExist(err) {
		t.Fatalf("outside sentinel was written: %v", err)
	}
}

func TestStoreSnapshotAndCleanup(t *testing.T) {
	store, _ := newTestStore(t)
	if err := store.Write("source.txt", strings.NewReader("snapshot"), false); err != nil {
		t.Fatal(err)
	}
	dir, inputs, cleanup, err := store.Snapshot(context.Background(), []string{"source.txt"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, inputs[0]))
	if err != nil || string(data) != "snapshot" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("snapshot was not cleaned: %v", err)
	}
}

func TestStoreListsSymlinkToDirectoryAsDirectory(t *testing.T) {
	store, root := newTestStore(t)
	if err := store.Mkdir("actual"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "actual"), filepath.Join(root, "linked")); err != nil {
		t.Skip(err)
	}
	entries, err := store.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name == "linked" {
			if !entry.Directory || !entry.Symlink || entry.MIME != "inode/directory" {
				t.Fatalf("unexpected symlink entry: %#v", entry)
			}
			return
		}
	}
	t.Fatal("linked directory not listed")
}
