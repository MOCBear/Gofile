package archive

import (
	"bytes"
	"testing"
)

func FuzzParseList(f *testing.F) {
	f.Add("Path = file.txt\nSize = 1\n\n")
	f.Add("Path = ../escape\nSize = -1\n\n")
	f.Fuzz(func(t *testing.T, input string) {
		_, _ = parseListReader(bytes.NewBufferString(input), 128)
	})
}

func FuzzValidateEntryPath(f *testing.F) {
	f.Add("folder/file.txt")
	f.Add("../escape")
	f.Fuzz(func(t *testing.T, input string) {
		_ = ValidateEntryPath(input)
	})
}
