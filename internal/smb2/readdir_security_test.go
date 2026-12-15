package smb2

import (
	"math"
	"testing"
)

func FuzzNextQueryDirectoryOutput(f *testing.F) {
	f.Add(uint32(4), 8)
	f.Add(uint32(math.MaxUint32), 8)
	f.Fuzz(func(t *testing.T, next uint32, size int) {
		if size < 0 {
			size = -(size + 1)
		}
		size %= 4096
		output := make([]byte, size)
		remaining, err := nextQueryDirectoryOutput(output, next)
		if uint64(next) > uint64(len(output)) {
			if err == nil {
				t.Fatal("oversized offset accepted")
			}
			return
		}
		if err != nil || len(remaining) != size-int(next) {
			t.Fatalf("valid offset failed: len=%d err=%v", len(remaining), err)
		}
	})
}

func TestNextQueryDirectoryOutputRejectsOversizedOffset(t *testing.T) {
	output := make([]byte, 8)
	if _, err := nextQueryDirectoryOutput(output, 9); err == nil {
		t.Fatal("expected malicious next entry offset to be rejected")
	}
	remaining, err := nextQueryDirectoryOutput(output, 8)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("valid boundary offset failed: len=%d err=%v", len(remaining), err)
	}
	remaining, err = nextQueryDirectoryOutput(output, 4)
	if err != nil || len(remaining) != 4 {
		t.Fatalf("valid offset failed: len=%d err=%v", len(remaining), err)
	}
}
