package fsstore

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"

	"gofile/internal/model"
)

func (s *Store) ListPage(ctx context.Context, rel, cursor string, limit int) ([]model.Entry, string, error) {
	clean, err := s.securePath(rel, true)
	if err != nil {
		return nil, "", err
	}
	offset := 0
	if cursor != "" {
		offset, err = strconv.Atoi(cursor)
		if err != nil || offset < 0 {
			return nil, "", errors.New("目录分页游标无效")
		}
	}
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	dir, err := s.tree.Open(clean)
	if err != nil {
		return nil, "", mapNotExist(err)
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return nil, "", err
	}
	if !info.IsDir() {
		return nil, "", errors.New("目标不是目录")
	}
	out := make([]model.Entry, 0, limit)
	position := 0
	for {
		if len(out) >= limit {
			return out, strconv.Itoa(position), nil
		}
		batch, readErr := dir.ReadDir(128)
		for _, item := range batch {
			position++
			if position <= offset {
				continue
			}
			if len(out) >= limit {
				return out, strconv.Itoa(position - 1), nil
			}
			if err := ctx.Err(); err != nil {
				return nil, "", err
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
		if readErr == io.EOF {
			return out, "", nil
		}
		if readErr != nil {
			return nil, "", readErr
		}
		if len(batch) == 0 {
			return out, "", nil
		}
	}
}
