package fsstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func (s *Store) Snapshot(ctx context.Context, paths []string) (string, []string, func(), error) {
	temp, err := os.MkdirTemp("", ".gofile-snapshot-*")
	if err != nil {
		return "", nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(temp) }
	inputs := make([]string, 0, len(paths))
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			cleanup()
			return "", nil, nil, err
		}
		source, err := s.securePath(rel, true)
		if err != nil {
			cleanup()
			return "", nil, nil, err
		}
		base := filepath.Base(source)
		if source == "." || base == string(filepath.Separator) || base == "." {
			base = "root"
		}
		name := base
		for suffix := 2; ; suffix++ {
			if _, err := os.Lstat(filepath.Join(temp, name)); errors.Is(err, os.ErrNotExist) {
				break
			} else if err != nil {
				cleanup()
				return "", nil, nil, err
			}
			name = fmt.Sprintf("%s-%d", base, suffix)
		}
		if err := s.copyToSnapshot(ctx, source, filepath.Join(temp, name)); err != nil {
			cleanup()
			return "", nil, nil, err
		}
		inputs = append(inputs, name)
	}
	return temp, inputs, cleanup, nil
}

func (s *Store) copyToSnapshot(ctx context.Context, source, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := s.tree.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("不压缩符号链接")
	}
	if info.IsDir() {
		if err := os.Mkdir(target, info.Mode().Perm()); err != nil {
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
			if err := s.copyToSnapshot(ctx, filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return errors.New("不支持压缩特殊文件")
	}
	in, err := s.tree.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := copyContext(ctx, out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func (s *Store) ImportDirectory(ctx context.Context, source, destination string) error {
	return s.ImportPath(ctx, source, destination)
}

func (s *Store) ImportPath(ctx context.Context, source, destination string) error {
	clean, err := s.securePath(destination, false)
	if err != nil || clean == "." {
		return ErrInvalidPath
	}
	staging, err := s.temporaryPath(filepath.Dir(clean), ".gofile-import-")
	if err != nil {
		return err
	}
	if err := s.tree.Mkdir(staging, 0o700); err != nil {
		return err
	}
	defer s.tree.RemoveAll(staging)
	payload := filepath.Join(staging, "payload")
	if err := s.copyFromSnapshot(ctx, source, payload); err != nil {
		return err
	}
	if _, err := s.tree.Lstat(clean); err == nil {
		return ErrConflict
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.tree.Rename(payload, clean)
}

func (s *Store) copyFromSnapshot(ctx context.Context, source, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("不导入符号链接")
	}
	if info.IsDir() {
		if err := s.tree.Mkdir(target, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := s.copyFromSnapshot(ctx, filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return errors.New("不导入特殊文件")
	}
	in, err := os.Open(source)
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
