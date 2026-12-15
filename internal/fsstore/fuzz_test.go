package fsstore

import (
	"path/filepath"
	"strings"
	"testing"
)

func FuzzCleanRelative(f *testing.F) {
	for _, value := range []string{"", ".", "a/b", "../escape", "/absolute", "C:/escape", "a\\b", "\x00"} {
		f.Add(value)
	}
	f.Fuzz(func(t *testing.T, input string) {
		clean, err := cleanRelative(input)
		if err != nil {
			return
		}
		if filepath.IsAbs(clean) || strings.ContainsRune(clean, '\x00') {
			t.Fatalf("unsafe clean path %q from %q", clean, input)
		}
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			t.Fatalf("escaping clean path %q from %q", clean, input)
		}
	})
}

func FuzzFuzzyScore(f *testing.F) {
	f.Add("gfr", "README.md", "GoFile/README.md")
	f.Add("中文", "中文.txt", "文档/中文.txt")
	f.Fuzz(func(t *testing.T, query, name, path string) {
		score, ok := FuzzyScore(query, name, path)
		if !ok && score != 0 {
			t.Fatalf("failed match returned score %d", score)
		}
	})
}
