package archive

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Entry struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Directory bool   `json:"directory"`
	Modified  string `json:"modified,omitempty"`
}

type Limits struct {
	MaxEntries          int
	MaxListBytes        int64
	MaxExtractBytes     int64
	MaxCompressionRatio int64
}

// DefaultLimits 返回归档操作的默认安全上限：
// 最多 5000 个条目、列表输出 8 MiB、展开 32 GiB、声明压缩比 1000 倍。
func DefaultLimits() Limits {
	return Limits{MaxEntries: 5000, MaxListBytes: 8 << 20, MaxExtractBytes: 32 << 30, MaxCompressionRatio: 1000}
}

// SevenZip 持有一个已解析绝对路径的 7zz 可执行文件和生效的限制。
// 两个字段在初始化后只读，可在多个并发请求间共享。
type SevenZip struct {
	Binary string
	Limits Limits
}

// New 使用默认限制查找 7zz 并返回 SevenZip。
func New(binary string) (*SevenZip, error) {
	return NewWithLimits(binary, DefaultLimits())
}

// NewWithLimits 查找 7zz 并应用自定义限制。binary 为空时使用 "7zz"；
// 未提供或非正的限制值回退到 DefaultLimits，避免零值关闭保护。
func NewWithLimits(binary string, limits Limits) (*SevenZip, error) {
	if binary == "" {
		binary = "7zz"
	}
	resolved, err := exec.LookPath(binary)
	if err != nil {
		return nil, fmt.Errorf("找不到 7-Zip 的 7zz，可执行文件: %w", err)
	}
	defaults := DefaultLimits()
	if limits.MaxEntries <= 0 {
		limits.MaxEntries = defaults.MaxEntries
	}
	if limits.MaxListBytes <= 0 {
		limits.MaxListBytes = defaults.MaxListBytes
	}
	if limits.MaxExtractBytes <= 0 {
		limits.MaxExtractBytes = defaults.MaxExtractBytes
	}
	if limits.MaxCompressionRatio <= 0 {
		limits.MaxCompressionRatio = defaults.MaxCompressionRatio
	}
	return &SevenZip{Binary: resolved, Limits: limits}, nil
}

// List 调用 7zz 列出归档内容并解析为 Entry 列表。
//
// 列表输出最多读取 MaxListBytes+1 字节。解析达到上限时先取消子进程并回收，
// 再返回“超过大小限制”，避免 7zz 阻塞在写满的管道上。解析失败、子进程失败
// 或调用方 context 取消都会返回对应错误；stderr 只保留尾部用于诊断。
func (z *SevenZip) List(ctx context.Context, archive string) ([]Entry, error) {
	listCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Windows 版 7z.exe 的控制台输出默认使用系统 OEM 代码页，而下面的解析器按
	// UTF-8 读取。显式指定 UTF-8 也保证 7zz 与 7zzs 在不同平台上输出一致。
	cmd := exec.CommandContext(listCtx, z.Binary, "l", "-slt", "-ba", "-sccUTF-8", "--", archive)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &boundedBuffer{max: 64 * 1024}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	limited := &io.LimitedReader{R: stdout, N: z.Limits.MaxListBytes + 1}
	entries, parseErr := parseListReader(limited, z.Limits.MaxEntries)
	if parseErr != nil {
		cancel()
		_ = cmd.Wait()
		return nil, parseErr
	}
	// 输出达到上限时解析器会停止读取，但 7zz 仍在向管道写入剩余数据。
	// 必须先取消子进程并回收，再检查错误，否则 cmd.Wait 会因管道写满而永久阻塞。
	if limited.N <= 0 {
		cancel()
		_ = cmd.Wait()
		return nil, errors.New("归档列表输出超过大小限制")
	}
	waitErr := cmd.Wait()
	if waitErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, commandError(waitErr, stderr.String())
	}
	return entries, nil
}

func parseList(output []byte) ([]Entry, error) {
	return parseListReader(bytes.NewReader(output), DefaultLimits().MaxEntries)
}

// parseListReader 解析 7zz 的 -slt 输出。输出以空行分隔条目，
// 每行采用 "Key = Value" 格式；Path 为空或仅含空白的条目会被忽略。
// 条目数超过 maxEntries 时返回错误，单行长度上限 256 KiB。
func parseListReader(reader io.Reader, maxEntries int) ([]Entry, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 32*1024), 256*1024)
	var entries []Entry
	var current *Entry
	flush := func() error {
		if current != nil && current.Path != "" {
			if len(entries) >= maxEntries {
				return errors.New("归档条目数量超过限制")
			}
			current.Name = path.Base(strings.TrimSuffix(current.Path, "/"))
			entries = append(entries, *current)
		}
		current = nil
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			if err := flush(); err != nil {
				return nil, err
			}
			continue
		}
		key, value, ok := strings.Cut(line, " = ")
		if !ok {
			continue
		}
		switch key {
		case "Path":
			if current != nil && current.Path != "" {
				if err := flush(); err != nil {
					return nil, err
				}
			}
			if current == nil {
				current = &Entry{}
			}
			value = strings.ReplaceAll(value, "\\", "/")
			if err := ValidateEntryPath(value); err != nil {
				return nil, err
			}
			current.Path = strings.TrimPrefix(path.Clean("/"+value), "/")
		case "Size":
			if current != nil {
				current.Size, _ = strconv.ParseInt(value, 10, 64)
				if current.Size < 0 {
					return nil, errors.New("归档条目大小无效")
				}
			}
		case "Modified":
			if current != nil {
				current.Modified = value
			}
		case "Folder":
			if current != nil {
				current.Directory = value == "+"
			}
		case "Symbolic Link", "Hard Link":
			if value != "" {
				return nil, errors.New("归档包含不安全的链接条目")
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

// ValidateEntryPath 校验归档内条目路径：拒绝空串、NUL、绝对路径、盘符路径
// 以及任意 ".." 路径段；反斜杠按分隔符处理。它用于防范归档路径穿越。
func ValidateEntryPath(name string) error {
	if name == "" || strings.ContainsRune(name, '\x00') || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") || (len(name) >= 2 && name[1] == ':') {
		return fmt.Errorf("归档包含不安全路径: %q", name)
	}
	normalized := strings.ReplaceAll(name, "\\", "/")
	for _, part := range strings.Split(normalized, "/") {
		if part == ".." {
			return fmt.Errorf("归档包含路径穿越: %q", name)
		}
	}
	return nil
}

// Create 在 workDir 内调用 7zz 创建 zip/7z/tar 归档，输出路径为 output，
// 输入项相对 workDir（通常来自 fsstore 快照）。明确拒绝 RAR 创建与其他格式。
// 7z 使用 64k 字典与 -mmt=1 以限制单任务 CPU/内存占用；进度通过 -bsp1 解析。
func (z *SevenZip) Create(ctx context.Context, workDir, output string, inputs []string, format string, progress func(float64)) error {
	if format != "zip" && format != "7z" && format != "tar" {
		return errors.New("7-Zip 仅配置为创建 ZIP、7z 或 TAR")
	}
	if len(inputs) == 0 {
		return errors.New("未选择要压缩的文件")
	}
	for _, name := range append([]string{output}, inputs...) {
		if strings.ContainsRune(name, '\x00') {
			return errors.New("文件名无效")
		}
	}
	args := []string{"a", "-t" + format, "-mmt=1", "-sccUTF-8"}
	if format == "7z" {
		args = append(args, "-md=64k", "-mfb=32")
	}
	args = append(args, "-bsp1", "-bso1", "-y", "--", output)
	args = append(args, inputs...)
	return z.run(ctx, workDir, progress, args...)
}

// Extract 解压归档全部内容，等价于 ExtractEntries 传入空条目列表。
func (z *SevenZip) Extract(ctx context.Context, archive, destination string, progress func(float64)) error {
	return z.ExtractEntries(ctx, archive, destination, nil, progress)
}

// ExtractEntries 解压归档全部或指定条目到 destination（必须尚不存在）。
//
// 流程：先列出归档、校验请求条目并检查声明大小/压缩比上限；随后解压到目标旁的
// 临时目录，同时由后台监视器每 200ms 检查实际展开的文件数、总大小、符号链接与
// 特殊文件，超限时取消 7zz。最终成功后才把临时目录重命名为目标，
// 因此失败/取消不会留下半解压结果，也不会覆盖已有目标。
func (z *SevenZip) ExtractEntries(ctx context.Context, archive, destination string, entries []string, progress func(float64)) error {
	listed, err := z.List(ctx, archive)
	if err != nil {
		return err
	}
	selected, err := selectEntries(listed, entries)
	if err != nil {
		return err
	}
	if err := z.checkDeclaredLimits(archive, selected); err != nil {
		return err
	}
	if _, err := os.Lstat(destination); err == nil {
		return errors.New("解压目标已存在")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(parent, ".gofile-extract-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	extractCtx, cancel := context.WithCancel(ctx)
	monitorDone := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-extractCtx.Done():
				monitorDone <- nil
				return
			case <-ticker.C:
				if _, _, err := inspectDirectory(temp, z.Limits); err != nil {
					monitorDone <- err
					cancel()
					return
				}
			}
		}
	}()
	args := []string{"x", archive, "-o" + temp, "-bsp1", "-bso1", "-y", "-sccUTF-8", "--"}
	args = append(args, entries...)
	runErr := z.run(extractCtx, parent, progress, args...)
	cancel()
	monitorErr := <-monitorDone
	if runErr != nil {
		if monitorErr != nil {
			return monitorErr
		}
		return runErr
	}
	if monitorErr != nil {
		return monitorErr
	}
	if _, _, err := inspectDirectory(temp, z.Limits); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(temp, destination)
}

// selectEntries 解析用户请求的条目列表并映射到归档实际条目。
// requested 为空表示全选；支持选择目录及其所有子项（前缀匹配）；
// 任一条目路径非法或未匹配到归档条目时返回错误/ErrNotExist。
func selectEntries(listed []Entry, requested []string) ([]Entry, error) {
	if len(requested) == 0 {
		return listed, nil
	}
	for _, entry := range requested {
		if err := ValidateEntryPath(entry); err != nil {
			return nil, err
		}
	}
	selected := make([]Entry, 0)
	matched := make(map[string]bool)
	for _, item := range listed {
		for _, requestedPath := range requested {
			clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(requestedPath, "\\", "/")), "/")
			if item.Path == clean || strings.HasPrefix(item.Path, strings.TrimSuffix(clean, "/")+"/") {
				selected = append(selected, item)
				matched[clean] = true
				break
			}
		}
	}
	for _, requestedPath := range requested {
		clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(requestedPath, "\\", "/")), "/")
		if !matched[clean] {
			return nil, os.ErrNotExist
		}
	}
	return selected, nil
}

// checkDeclaredLimits 在真正解压前根据归档列表声明的条目数、总大小与压缩比
// 做预检，并检查 int64 溢出；它不能替代解压后的实际大小检查（inspectDirectory）。
func (z *SevenZip) checkDeclaredLimits(archive string, entries []Entry) error {
	if len(entries) > z.Limits.MaxEntries {
		return errors.New("归档条目数量超过限制")
	}
	var total int64
	for _, entry := range entries {
		if entry.Size < 0 || (entry.Size > 0 && total > math.MaxInt64-entry.Size) {
			return errors.New("归档声明大小无效")
		}
		total += entry.Size
	}
	if total > z.Limits.MaxExtractBytes {
		return errors.New("归档展开大小超过限制")
	}
	info, err := os.Stat(archive)
	if err != nil {
		return err
	}
	if info.Size() > 0 && total > 0 {
		ratio := z.Limits.MaxCompressionRatio
		if info.Size() <= math.MaxInt64/ratio && total > info.Size()*ratio {
			return errors.New("归档压缩比超过安全限制")
		}
	}
	return nil
}

// inspectDirectory 递归统计解压临时目录的实际条目数与普通文件总大小，
// 同时拒绝符号链接与特殊文件。任何超限都会中止解压并清理临时目录。
func inspectDirectory(root string, limits Limits) (int, int64, error) {
	count := 0
	var total int64
	err := filepath.WalkDir(root, func(name string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == root {
			return nil
		}
		count++
		if count > limits.MaxEntries {
			return errors.New("解压后的文件数量超过限制")
		}
		if item.Type()&os.ModeSymlink != 0 {
			return errors.New("归档包含不安全的符号链接")
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("归档包含不支持的特殊文件")
		}
		if info.Mode().IsRegular() {
			if info.Size() < 0 || total > math.MaxInt64-info.Size() {
				return errors.New("解压后的文件大小无效")
			}
			total += info.Size()
			if total > limits.MaxExtractBytes {
				return errors.New("解压后的实际大小超过限制")
			}
		}
		return nil
	})
	return count, total, err
}

// OpenEntry 把归档内指定文件条目解压到私有临时目录并打开用于预览。
// 先校验条目路径与列表中的声明大小，再检查解压后文件类型为普通文件且
// 不超过 maxSize。返回的文件、大小与清理函数必须由调用方关闭/调用；
// 清理函数同时关闭文件并删除临时目录，可重复调用安全。
func (z *SevenZip) OpenEntry(ctx context.Context, archive, entry string, maxSize int64) (*os.File, int64, func(), error) {
	if err := ValidateEntryPath(entry); err != nil {
		return nil, 0, nil, err
	}
	entries, err := z.List(ctx, archive)
	if err != nil {
		return nil, 0, nil, err
	}
	found := false
	for _, item := range entries {
		if item.Path == strings.TrimPrefix(path.Clean("/"+entry), "/") && !item.Directory {
			found = true
			if maxSize > 0 && item.Size > maxSize {
				return nil, 0, nil, errors.New("归档内文件超过预览大小限制")
			}
		}
	}
	if !found {
		return nil, 0, nil, os.ErrNotExist
	}
	temp, err := os.MkdirTemp("", ".gofile-preview-*")
	if err != nil {
		return nil, 0, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(temp) }
	if err := z.run(ctx, filepath.Dir(archive), nil, "x", archive, "-o"+temp, "-mmt=1", "-y", "--", entry); err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	output := filepath.Join(temp, filepath.FromSlash(entry))
	info, err := os.Lstat(output)
	if err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	if !info.Mode().IsRegular() || (maxSize > 0 && info.Size() > maxSize) {
		cleanup()
		return nil, 0, nil, errors.New("归档内文件超过预览大小限制或类型不安全")
	}
	file, err := os.Open(output)
	if err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	return file, info.Size(), func() { _ = file.Close(); cleanup() }, nil
}

func (z *SevenZip) ReadEntry(ctx context.Context, archive, entry string, maxSize int64) ([]byte, error) {
	file, size, cleanup, err := z.OpenEntry(ctx, archive, entry, maxSize)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size || (maxSize > 0 && int64(len(data)) > maxSize) {
		return nil, errors.New("归档内文件读取不完整或超过预览大小限制")
	}
	return data, nil
}

type boundedBuffer struct {
	buffer bytes.Buffer
	max    int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	remaining := b.max - b.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			b.buffer.Write(p[:remaining])
		} else {
			b.buffer.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string { return b.buffer.String() }

var progressPattern = regexp.MustCompile(`(?:^|\s)(\d{1,3})%`)

// run 在 workDir 中运行 7zz，并异步读取 -bsp1 进度输出。
// 子进程绑定由 ctx 派生的可取消 context；当进度扫描器出错（例如单行超过
// 256 KiB）时会主动取消子进程，避免其阻塞在无人读取的 stdout 管道上。
// 成功返回前会回调 100%；失败时优先返回 context 错误，否则返回截断后的 stderr。
func (z *SevenZip) run(ctx context.Context, workDir string, progress func(float64), args ...string) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, z.Binary, args...)
	cmd.Dir = workDir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr := &boundedBuffer{max: 64 * 1024}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	var scanErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 32*1024), 256*1024)
		scanner.Split(scanProgress)
		for scanner.Scan() {
			match := progressPattern.FindStringSubmatch(scanner.Text())
			if len(match) == 2 && progress != nil {
				value, _ := strconv.ParseFloat(match[1], 64)
				progress(value)
			}
		}
		scanErr = scanner.Err()
	}()
	<-done
	// 扫描器出错（例如单行过长）时会提前离开循环，剩余 stdout 无人读取。
	// 这里主动取消子进程，避免其阻塞在管道写入上导致 Wait 卡死。
	if scanErr != nil {
		cancel()
	}
	err = cmd.Wait()
	if scanErr != nil {
		return scanErr
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return commandError(err, stderr.String())
	}
	if progress != nil {
		progress(100)
	}
	return nil
}

func scanProgress(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func commandError(err error, stderr string) error {
	stderr = strings.TrimSpace(stderr)
	if len(stderr) > 2000 {
		stderr = stderr[len(stderr)-2000:]
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if stderr != "" {
		return fmt.Errorf("7-Zip: %s", stderr)
	}
	return fmt.Errorf("7-Zip: %w", err)
}
