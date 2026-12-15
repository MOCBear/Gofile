package fsstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestStressLargeDirectoryAndGlobalSearch(t *testing.T) {
	if os.Getenv("GOFILE_STRESS") != "1" {
		t.Skip("set GOFILE_STRESS=1 to run stress tests")
	}
	store, root := newTestStore(t)
	const count = 100000
	for i := 0; i < count; i++ {
		name := filepath.Join(root, fmt.Sprintf("file-%06d.txt", i))
		if err := os.WriteFile(name, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entries, next, err := store.ListPage(context.Background(), "", "", 500)
	if err != nil || len(entries) != 500 || next == "" {
		t.Fatalf("large directory page len=%d next=%q err=%v", len(entries), next, err)
	}
	var final FuzzyBatch
	if err := store.GlobalSearch(context.Background(), "file099999", 100, func(batch FuzzyBatch) error {
		if batch.Complete {
			final = batch
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(final.Entries) != 1 || final.Entries[0].Path != "file-099999.txt" {
		t.Fatalf("unexpected large directory fuzzy results: %#v", final.Entries)
	}
}
