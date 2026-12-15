package fsstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gofile/internal/model"
)

var (
	ErrInvalidPath = errors.New("路径无效或超出管理根目录")
	ErrConflict    = errors.New("目标已存在")
	ErrNotFound    = errors.New("文件或目录不存在")
)

type Store struct {
	root string
	tree *os.Root
}

func New(root string) (*Store, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("管理根目录不可用: %s", root)
	}
	tree, err := os.OpenRoot(resolved)
	if err != nil {
		return nil, err
	}
	return &Store{root: resolved, tree: tree}, nil
}

func (s *Store) Root() string { return s.root }

func cleanRelative(rel string) (string, error) {
	if strings.ContainsRune(rel, '\x00') {
		return "", ErrInvalidPath
	}
	rel = strings.ReplaceAll(rel, "\\", "/")
	for _, part := range strings.Split(rel, "/") {
		if part == ".." {
			return "", ErrInvalidPath
		}
	}
	if strings.HasPrefix(rel, "/") || (len(rel) >= 2 && rel[1] == ':') {
		return "", ErrInvalidPath
	}
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if clean == "" {
		return ".", nil
	}
	return filepath.FromSlash(clean), nil
}

func (s *Store) Resolve(rel string, mustExist bool) (string, error) {
	clean, err := cleanRelative(rel)
	if err != nil {
		return "", err
	}
	candidate := filepath.Join(s.root, clean)
	if err := s.contained(candidate); err != nil {
		return "", err
	}
	check := candidate
	if !mustExist && candidate != s.root {
		check = filepath.Dir(candidate)
	}
	resolved, err := filepath.EvalSymlinks(check)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if mustExist {
				return "", ErrNotFound
			}
			return "", err
		}
		return "", err
	}
	if err := s.contained(resolved); err != nil {
		return "", err
	}
	if mustExist || candidate == s.root {
		return resolved, nil
	}
	candidate = filepath.Join(resolved, filepath.Base(candidate))
	if err := s.contained(candidate); err != nil {
		return "", err
	}
	return candidate, nil
}

func (s *Store) securePath(rel string, followFinal bool) (string, error) {
	resolved, err := s.Resolve(rel, followFinal)
	if err != nil {
		return "", err
	}
	relative, err := s.Relative(resolved)
	if err != nil {
		return "", err
	}
	return cleanRelative(relative)
}

func (s *Store) contained(name string) error {
	rel, err := filepath.Rel(s.root, name)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ErrInvalidPath
	}
	return nil
}

func (s *Store) Relative(name string) (string, error) {
	if err := s.contained(name); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(s.root, name)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return "", nil
	}
	return filepath.ToSlash(rel), nil
}

func (s *Store) List(ctx context.Context, rel string) ([]model.Entry, error) {
	clean, err := s.securePath(rel, true)
	if err != nil {
		return nil, err
	}
	dir, err := s.tree.Open(clean)
	if err != nil {
		return nil, mapNotExist(err)
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("目标不是目录")
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]model.Entry, 0, len(entries))
	for _, item := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entryPath := joinRel(rel, item.Name())
		itemRel, err := s.securePath(entryPath, true)
		if err != nil {
			continue
		}
		info, err := s.tree.Stat(itemRel)
		if err != nil {
			continue
		}
		linkRel, err := s.securePath(entryPath, false)
		if err != nil {
			continue
		}
		linkInfo, err := s.tree.Lstat(linkRel)
		if err != nil {
			continue
		}
		directory := info.IsDir()
		out = append(out, model.Entry{Name: item.Name(), Path: entryPath, Directory: directory, Size: info.Size(), ModTime: info.ModTime(), MIME: fileMIME(item.Name(), directory), Symlink: linkInfo.Mode()&os.ModeSymlink != 0})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Directory != out[j].Directory {
			return out[i].Directory
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (s *Store) Stat(rel string) (model.Entry, error) {
	clean, err := s.securePath(rel, true)
	if err != nil {
		return model.Entry{}, err
	}
	info, err := s.tree.Stat(clean)
	if err != nil {
		return model.Entry{}, mapNotExist(err)
	}
	linkRel, err := s.securePath(rel, false)
	if err != nil {
		return model.Entry{}, err
	}
	linkInfo, err := s.tree.Lstat(linkRel)
	if err != nil {
		return model.Entry{}, mapNotExist(err)
	}
	return model.Entry{Name: info.Name(), Path: rel, Directory: info.IsDir(), Size: info.Size(), ModTime: info.ModTime(), MIME: fileMIME(info.Name(), info.IsDir()), Symlink: linkInfo.Mode()&os.ModeSymlink != 0}, nil
}

func (s *Store) Open(rel string) (*os.File, model.Entry, error) {
	clean, err := s.securePath(rel, true)
	if err != nil {
		return nil, model.Entry{}, err
	}
	f, err := s.tree.Open(clean)
	if err != nil {
		return nil, model.Entry{}, mapNotExist(err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, model.Entry{}, err
	}
	if info.IsDir() {
		f.Close()
		return nil, model.Entry{}, errors.New("目录不能直接下载")
	}
	linkRel, linkErr := s.securePath(rel, false)
	linkInfo, _ := s.tree.Lstat(linkRel)
	if linkErr != nil {
		linkInfo = nil
	}
	entry := model.Entry{Name: info.Name(), Path: rel, Directory: false, Size: info.Size(), ModTime: info.ModTime(), MIME: fileMIME(info.Name(), false), Symlink: linkInfo != nil && linkInfo.Mode()&os.ModeSymlink != 0}
	return f, entry, nil
}

func (s *Store) Mkdir(rel string) error {
	clean, err := s.securePath(rel, false)
	if err != nil {
		return err
	}
	if clean == "." {
		return ErrConflict
	}
	if err := s.tree.Mkdir(clean, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrConflict
		}
		return mapNotExist(err)
	}
	return nil
}

func (s *Store) CreateFile(rel string) error {
	clean, err := s.securePath(rel, false)
	if err != nil {
		return err
	}
	if clean == "." {
		return ErrConflict
	}
	f, err := s.tree.OpenFile(clean, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrConflict
		}
		return mapNotExist(err)
	}
	return f.Close()
}

func (s *Store) Write(rel string, r io.Reader, overwrite bool) error {
	clean, err := s.securePath(rel, false)
	if err != nil {
		return err
	}
	if clean == "." {
		return ErrInvalidPath
	}
	target := clean
	if overwrite {
		if info, err := s.tree.Lstat(clean); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
			return ErrInvalidPath
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		target, err = s.temporaryPath(filepath.Dir(clean), ".gofile-upload-")
		if err != nil {
			return err
		}
	}
	f, err := s.tree.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrConflict
		}
		return mapNotExist(err)
	}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok || overwrite {
			_ = s.tree.Remove(target)
		}
	}()
	if _, err = io.Copy(f, r); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if overwrite {
		if err = s.tree.Rename(target, clean); err != nil {
			return err
		}
	}
	ok = true
	return nil
}

func (s *Store) Delete(paths []string) error {
	if len(paths) == 0 {
		return errors.New("未选择项目")
	}
	cleaned := make([]string, len(paths))
	for i, rel := range paths {
		clean, err := s.securePath(rel, false)
		if err != nil || clean == "." {
			return ErrInvalidPath
		}
		cleaned[i] = clean
	}
	for _, clean := range cleaned {
		if _, err := s.tree.Lstat(clean); err != nil {
			return mapNotExist(err)
		}
		if err := s.tree.RemoveAll(clean); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Rename(from, to string) error {
	source, err := s.securePath(from, false)
	if err != nil || source == "." {
		return ErrInvalidPath
	}
	target, err := s.securePath(to, false)
	if err != nil || target == "." {
		return ErrInvalidPath
	}
	if _, err := s.tree.Lstat(source); err != nil {
		return mapNotExist(err)
	}
	if _, err := s.tree.Lstat(target); err == nil {
		return ErrConflict
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.tree.Rename(source, target)
}

func (s *Store) Transfer(ctx context.Context, sources []string, destination, conflict string, move bool, progress func(int)) error {
	if len(sources) == 0 {
		return errors.New("未选择项目")
	}
	if conflict != "" && conflict != "rename" && conflict != "overwrite" && conflict != "error" {
		return errors.New("冲突处理策略无效")
	}
	destDir, err := s.securePath(destination, true)
	if err != nil {
		return err
	}
	info, err := s.tree.Stat(destDir)
	if err != nil {
		return mapNotExist(err)
	}
	if !info.IsDir() {
		return errors.New("目标不是目录")
	}
	for i, rel := range sources {
		if err := ctx.Err(); err != nil {
			return err
		}
		source, err := s.securePath(rel, false)
		if err != nil || source == "." {
			return ErrInvalidPath
		}
		if _, err := s.tree.Lstat(source); err != nil {
			return mapNotExist(err)
		}
		target := filepath.Join(destDir, filepath.Base(source))
		inside, err := pathWithin(source, target)
		if err != nil {
			return err
		}
		if inside && source != target {
			return errors.New("不能复制或移动到自身内部")
		}
		if source == target {
			if conflict == "overwrite" || !move {
				if conflict == "rename" || conflict == "" {
					if !move {
						target, err = s.resolveConflict(target, conflict)
						if err != nil {
							return err
						}
					}
				} else {
					return errors.New("源与目标相同，不能覆盖")
				}
			}
			if move && source == target {
				if progress != nil {
					progress(i + 1)
				}
				continue
			}
		} else {
			target, err = s.resolveConflict(target, conflict)
			if err != nil {
				return err
			}
		}
		if err := s.commitTransfer(ctx, source, target, conflict == "overwrite", move); err != nil {
			return err
		}
		if progress != nil {
			progress(i + 1)
		}
	}
	return nil
}

func pathWithin(source, target string) (bool, error) {
	rel, err := filepath.Rel(source, target)
	if err != nil {
		return false, err
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)), nil
}

func (s *Store) resolveConflict(target, strategy string) (string, error) {
	if _, err := s.tree.Lstat(target); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return target, nil
		}
		return "", err
	}
	switch strategy {
	case "rename", "":
		ext := filepath.Ext(target)
		base := strings.TrimSuffix(target, ext)
		for i := 1; i < 10000; i++ {
			candidate := fmt.Sprintf("%s 副本", base)
			if i > 1 {
				candidate = fmt.Sprintf("%s 副本 %d", base, i)
			}
			candidate += ext
			if _, err := s.tree.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
				return candidate, nil
			} else if err != nil {
				return "", err
			}
		}
	case "overwrite":
		return target, nil
	}
	return "", ErrConflict
}

func (s *Store) temporaryPath(parent, prefix string) (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return filepath.Join(parent, prefix+hex.EncodeToString(buf)), nil
}

func (s *Store) commitTransfer(ctx context.Context, source, target string, overwrite, move bool) error {
	staging, err := s.temporaryPath(filepath.Dir(target), ".gofile-transfer-")
	if err != nil {
		return err
	}
	if err := s.tree.Mkdir(staging, 0o700); err != nil {
		return err
	}
	defer func() { _ = s.tree.RemoveAll(staging) }()
	payload := filepath.Join(staging, "payload")
	if err := s.copyTreePath(ctx, source, payload); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	backup := ""
	if _, err := s.tree.Lstat(target); err == nil {
		if !overwrite {
			return ErrConflict
		}
		backup = filepath.Join(staging, "backup")
		if err := s.tree.Rename(target, backup); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := s.tree.Rename(payload, target); err != nil {
		if backup != "" {
			if restoreErr := s.tree.Rename(backup, target); restoreErr != nil {
				return fmt.Errorf("提交目标失败: %w；恢复原目标失败: %v", err, restoreErr)
			}
		}
		return err
	}
	if move {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.tree.RemoveAll(source); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) copyTreePath(ctx context.Context, source, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := s.tree.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("不复制符号链接")
	}
	if info.IsDir() {
		if err := s.tree.Mkdir(target, info.Mode().Perm()); err != nil {
			return err
		}
		dir, err := s.tree.Open(source)
		if err != nil {
			return err
		}
		entries, readErr := dir.ReadDir(-1)
		closeErr := dir.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		for _, entry := range entries {
			if err := s.copyTreePath(ctx, filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return errors.New("不支持复制特殊文件")
	}
	in, err := s.tree.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := s.tree.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := copyContext(ctx, out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 64*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		n, err := src.Read(buf)
		if n > 0 {
			w, writeErr := dst.Write(buf[:n])
			written += int64(w)
			if writeErr != nil {
				return written, writeErr
			}
		}
		if err == io.EOF {
			return written, nil
		}
		if err != nil {
			return written, err
		}
	}
}

func (s *Store) Search(ctx context.Context, rel, query string, limit int) ([]model.Entry, error) {
	base, err := s.securePath(rel, true)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	var result FuzzyBatch
	err = s.fuzzySearch(ctx, base, query, limit, func(batch FuzzyBatch) error {
		result = batch
		return nil
	})
	if err != nil {
		return nil, err
	}
	if result.Entries == nil {
		return []model.Entry{}, nil
	}
	return result.Entries, nil
}

func mapNotExist(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if strings.Contains(err.Error(), "path escapes from parent") {
		return ErrInvalidPath
	}
	return err
}

func joinRel(base, name string) string {
	if base == "" || base == "." {
		return name
	}
	return path.Join(base, name)
}

func fileMIME(name string, dir bool) string {
	if dir {
		return "inode/directory"
	}
	value := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if value == "" {
		return "application/octet-stream"
	}
	return value
}
