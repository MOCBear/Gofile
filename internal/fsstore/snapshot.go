package fsstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Snapshot 把一组根内路径复制到系统临时目录下的私有快照，供 7-Zip 等外部工具使用。
//
// 返回快照根目录、在其中对应的输入名称列表和清理函数。调用方必须在用完后调用清理函数。
// 复制会拒绝符号链接与特殊文件，保留目录权限（先可写创建、后恢复），
// 目标名称冲突时自动追加 -2、-3 后缀。任一步骤失败或 context 取消都会立即清理已创建内容。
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

// copyToSnapshot 递归复制根内路径到快照目录。与 Store 内复制不同，
// 它写的是系统临时目录（非 os.Root），因此先 Lstat 拒绝符号链接，
// 用 O_EXCL 创建目标文件，并保留最后修改语义以外的基本权限信息。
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
		// 使用临时可写权限创建，递归完成后再恢复源权限，避免只读目录导致子项写入失败。
		if err := os.Mkdir(target, 0o700); err != nil {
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
		return os.Chmod(target, info.Mode().Perm())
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

// ImportPath 把外部临时目录中的文件或目录安全导入管理根目录。
//
// 先在目标父目录创建暂存目录，把 source 递归复制进 staging/payload，
// 确认目标不存在后重命名为目标。这样导入过程不会把半成品暴露给用户，
// 失败或取消由 defer 删除暂存目录。目标路径不跟随最终符号链接，且已存在时返回 ErrConflict。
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

// copyFromSnapshot 把外部快照/解压结果递归复制进 os.Root 管理的暂存路径。
// 拒绝符号链接与特殊文件；目录先以 0700 创建再恢复源权限；文件以 O_EXCL 创建，
// fsync 后关闭。ctx 在各层检查以支持取消。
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
		if err := s.tree.Mkdir(target, 0o700); err != nil {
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
		return s.tree.Chmod(target, info.Mode().Perm())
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
