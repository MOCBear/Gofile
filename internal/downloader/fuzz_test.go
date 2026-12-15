package downloader

import (
	"strings"
	"testing"
	"unicode"
)

func FuzzValidateDownload(f *testing.F) {
	f.Add("https://example.com/file", "file.txt", "")
	f.Add("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", "", "")
	f.Fuzz(func(t *testing.T, rawURL, name, destination string) {
		_ = Validate(Request{URL: rawURL, Name: name, Destination: destination})
	})
}

func FuzzContentRange(f *testing.F) {
	f.Add("bytes 0-99/100")
	f.Add("bytes 99-0/100")
	f.Fuzz(func(t *testing.T, input string) {
		start, end, total, err := parseContentRange(input)
		if err == nil && (start < 0 || end < start || total >= 0 && end >= total) {
			t.Fatalf("invalid range accepted: start=%d end=%d total=%d", start, end, total)
		}
	})
}

func FuzzCleanDerivedName(f *testing.F) {
	f.Add("file.txt")
	f.Add("../file.txt")
	f.Fuzz(func(t *testing.T, input string) {
		name := cleanDerivedName(input)
		if strings.ContainsAny(name, "/\\\x00") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			t.Fatalf("unsafe derived name %q", name)
		}
	})
}
