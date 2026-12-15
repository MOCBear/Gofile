package archive

import (
	archivezip "archive/zip"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func testSevenZip(t *testing.T) *SevenZip {
	t.Helper()
	binary, err := exec.LookPath("7zz")
	if err != nil {
		t.Skip("7zz not installed")
	}
	z, err := New(binary)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func TestValidateEntryPath(t *testing.T) {
	for _, name := range []string{"../escape", "a/../../escape", "/absolute", `C:\\escape`, "", "a\\..\\escape"} {
		if err := ValidateEntryPath(name); err == nil {
			t.Errorf("expected %q to be rejected", name)
		}
	}
	for _, name := range []string{"folder/file.txt", "中文 文件.txt", "a/./b"} {
		if err := ValidateEntryPath(name); err != nil {
			t.Errorf("expected %q to be accepted: %v", name, err)
		}
	}
}

func TestSevenZipCreateListExtractFormats(t *testing.T) {
	z := testSevenZip(t)
	for _, format := range []string{"zip", "7z", "tar"} {
		t.Run(format, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "folder"), 0o755); err != nil {
				t.Fatal(err)
			}
			content := []byte("GoFile 7-Zip integration")
			if err := os.WriteFile(filepath.Join(root, "folder", "中文 file.txt"), content, 0o644); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(root, "output."+format)
			progress := -1.0
			if err := z.Create(context.Background(), root, output, []string{"folder"}, format, func(value float64) { progress = value }); err != nil {
				t.Fatal(err)
			}
			entries, err := z.List(context.Background(), output)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, entry := range entries {
				if entry.Path == "folder/中文 file.txt" {
					found = true
				}
			}
			if !found {
				t.Fatalf("archived file not listed: %#v", entries)
			}
			destination := filepath.Join(root, "extracted")
			if err := z.Extract(context.Background(), output, destination, nil); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(destination, "folder", "中文 file.txt"))
			if err != nil || string(data) != string(content) {
				t.Fatalf("data=%q err=%v", data, err)
			}
			if progress < 0 {
				t.Fatal("progress callback was not called")
			}
		})
	}
}

func TestSevenZipRejectsMaliciousArchive(t *testing.T) {
	z := testSevenZip(t)
	root := t.TempDir()
	name := filepath.Join(root, "malicious.zip")
	file, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	writer := archivezip.NewWriter(file)
	entry, err := writer.Create("../escape.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = entry.Write([]byte("bad"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := z.List(context.Background(), name); err == nil {
		t.Fatal("expected malicious archive to be rejected")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("unexpected escaped file: %v", err)
	}
}

func TestSevenZipReadEntryFromReadOnlyDirectory(t *testing.T) {
	z := testSevenZip(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "entry.txt"), []byte("readable"), 0o644); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(root, "archive.zip")
	if err := z.Create(context.Background(), root, name, []string{"entry.txt"}, "zip", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o555); err != nil {
		t.Skip(err)
	}
	defer os.Chmod(root, 0o755)
	data, err := z.ReadEntry(context.Background(), name, "entry.txt", 1024)
	if err != nil || string(data) != "readable" {
		t.Fatalf("data=%q err=%v", data, err)
	}
}

func TestSevenZipResourceLimits(t *testing.T) {
	z := testSevenZip(t)
	z.Limits.MaxEntries = 1
	input := []byte("Path = one.txt\nSize = 1\n\nPath = two.txt\nSize = 1\n\n")
	if _, err := parseListReader(bytes.NewReader(input), 1); err == nil {
		t.Fatal("expected entry count limit")
	}
	root := t.TempDir()
	name := filepath.Join(root, "tiny.zip")
	if err := os.WriteFile(name, []byte{1}, 0o644); err != nil {
		t.Fatal(err)
	}
	z.Limits.MaxEntries = 100
	z.Limits.MaxExtractBytes = 1024
	z.Limits.MaxCompressionRatio = 1000
	if err := z.checkDeclaredLimits(name, []Entry{{Path: "large.bin", Size: 1001}}); err == nil {
		t.Fatal("expected compression ratio limit")
	}
	if err := z.checkDeclaredLimits(name, []Entry{{Path: "large.bin", Size: 1025}}); err == nil {
		t.Fatal("expected expanded size limit")
	}
}

func TestSevenZipRejectsRarCreation(t *testing.T) {
	z := testSevenZip(t)
	if err := z.Create(context.Background(), t.TempDir(), "output.rar", []string{"file"}, "rar", nil); err == nil {
		t.Fatal("RAR creation should be unsupported")
	}
}
