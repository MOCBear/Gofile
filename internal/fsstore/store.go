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

// New 打开本地管理根目录。
// 先把 root 转为绝对路径并解析符号链接，确认目标存在且是目录，
// 再通过 os.OpenRoot 创建受内核约束的根句柄。后续所有相对路径访问
// 都以该真实目录为边界，不会因为根目录本身的别名而绕过包含检查。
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

// cleanRelative 把用户/协议传入的相对路径规范化为根内的本地相对路径。
// 它拒绝 NUL 字节、".." 段、Unix 绝对路径和 Windows 盘符路径，
// 将反斜杠视为分隔符并折叠 "." 与重复分隔符；空路径归一化为 "."。
// 该函数只做词法处理，不访问磁盘，真正的越界检查由 Resolve/contained 完成。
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

// securePath 把相对路径安全解析为可直接传给 os.Root 的相对路径。
// followFinal 决定是否跟随最终路径上的符号链接：
//   - 读取/列目录时传 true，并验证解析结果仍在根目录内；
//   - 写入/重命名/删除时传 false，只解析父目录，避免攻击者把最终目标
//     替换成指向根外目录的符号链接后让操作跟随出去。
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

// contained 检查绝对路径 name 是否位于管理根目录内（或等于根目录本身）。
// 使用 filepath.Rel 判断，拒绝 ".."、绝对结果和跨平台路径分隔符边界，
// 是 Resolve 之后的第二道包含检查。
func (s *Store) contained(name string) error {
	rel, err := filepath.Rel(s.root, name)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ErrInvalidPath
	}
	return nil
}

// Relative 把根内的绝对路径转换为对外展示与接口使用的相对路径（使用 "/"）。
// 不在根内的路径返回 ErrInvalidPath。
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

// List 列出目录（rel）的一层子项，按“目录优先、名称不区分大小写”排序。
// 每一项都会重新解析并做根内检查；无法安全访问的条目会被跳过而不是让
// 整个目录列表失败。符号链接标记通过 Lstat 单独获取，文件 MIME 类型
// 由扩展名推导。ctx 在遍历过程中被检查以支持大目录取消。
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

// Stat 返回单个路径的元数据。目标存在性要求为真；
// 目录判断使用跟随符号链接后的 Stat，同时用 Lstat 记录是否为符号链接。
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

// Open 打开一个普通文件用于下载或预览，同时返回其元数据。
// 目录会被拒绝；如果路径本身是符号链接，返回的 Entry.Symlink 为 true。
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

// Mkdir 在根内创建单个目录（不递归创建父目录）。
// 已存在返回 ErrConflict，路径最终目标不跟随符号链接。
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

// CreateFile 独占创建一个空文件（O_EXCL），已存在时返回 ErrConflict。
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

// Write 把 r 的内容写入 rel。
//
// overwrite=false 时用 O_EXCL 独占创建，目标已存在返回 ErrConflict，
// 失败时删除半成品。overwrite=true 时先在同目录写临时文件、fsync、关闭，
// 最后通过 Rename 原子替换目标；目标为目录、符号链接或特殊文件时拒绝覆盖。
// 覆盖路径上的 Rename 在 POSIX 语义下原子替换，避免读方看到截断的文件。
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

// Delete 依次删除多个路径（目录为递归删除）。
// 先对所有路径做安全检查并确认存在，再逐个 RemoveAll；
// 任一路径非法或不存在时不会执行后面的删除。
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

// Rename 在根内重命名单个路径。源与目标都不跟随最终符号链接；
// 目标已存在返回 ErrConflict，避免无意覆盖。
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

// Transfer 把 sources 复制或移动到 destination 目录。
//
// conflict 支持 "rename"（默认，自动添加“副本”后缀）、"overwrite" 与 "error"。
// 每个源都会检查：不能是根目录、必须存在、不能移动到自身内部。
// 源与目标相同且为移动时直接跳过；复制到同一位置时按冲突策略生成副本。
// 真正的复制通过 commitTransfer 在目标旁的暂存目录完成，成功后原子提交；
// progress 在每个源处理完成后回调已完成数量。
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

// resolveConflict 根据策略处理目标已存在的情况：
// "rename"/"" 依次尝试“名字 副本”“名字 副本 2”…，最多 9999 次；
// "overwrite" 直接返回原目标；“error” 返回 ErrConflict。
// 目标不存在时原样返回。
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

// commitTransfer 用“暂存目录 + 备份 + 重命名”实现带回滚的复制/移动提交。
//
// 步骤：
//  1. 在目标父目录创建随机命名的暂存目录；
//  2. 把源数据复制到 staging/payload（拒绝符号链接与特殊文件）；
//  3. 若目标存在且允许覆盖，先把旧目标移动到 staging/backup；
//  4. 把 payload 重命名为目标；失败则尝试把备份恢复回目标；
//  5. 移动模式下最后删除源。目标提交完成后不再响应取消，避免报告失败但已覆盖目标。
//
// 暂存目录在函数返回时由 defer 清理，成功路径中它只含被替换的旧目标。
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
		// 目标已经完成重命名提交，此时不能再因取消而返回失败：
		// 否则调用方会认为操作被中止，但目标实际已被覆盖。
		if err := s.tree.RemoveAll(source); err != nil {
			return err
		}
	}
	return nil
}

// copyTreePath 递归复制根内路径，支持普通文件与目录，拒绝符号链接和特殊文件。
// 目录先以 0700 创建，子项复制完成后再恢复源目录权限，避免只读目录阻断写入；
// 文件先 O_EXCL 创建并复制、fsync 后关闭。ctx 在每一层与 copyContext 中检查。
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
		// 先用可写权限创建目录，待子项复制完成后再恢复源目录权限。
		// 直接按源权限创建会让 0555 等只读目录无法写入子项。
		if err := s.tree.Mkdir(target, 0o700); err != nil {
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
		return s.tree.Chmod(target, info.Mode().Perm())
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

// copyContext 以 64 KiB 缓冲区在检查 context 的同时复制数据，
// 返回已写入字节数；取消、读错误或写错误都会立即中止。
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

// Search 在 rel 目录内做模糊搜索并最多返回 limit 个结果（默认 200，上限 1000）。
// 查询为空或结果为空时返回空切片；底层使用 fuzzySearch 的流式批次做聚合。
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

// mapNotExist 把底层 os.ErrNotExist 统一映射为 ErrNotFound，
// 并把 os.Root 的越界错误映射为 ErrInvalidPath，便于上层统一映射 HTTP 状态。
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
