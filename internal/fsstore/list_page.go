package fsstore

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"

	"gofile/internal/model"
)

// ListPage 以游标分页方式列出目录，供前端大目录按 ~500 项分批加载。
//
// cursor 是已返回条目的偏移量（十进制字符串），空表示从头开始；
// limit 默认与上限均为 500。返回的下一页游标只在该目录内容未发生增删时稳定，
// 有更多数据时 nextCursor 非空，否则返回空字符串。目录项同样会做根内安全检查，
// 无法解析的条目跳过但游标位置仍计入已读取数量，避免分页错位或死循环。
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
