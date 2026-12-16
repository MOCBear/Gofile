package fsstore

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"gofile/internal/model"
)

type FuzzyBatch struct {
	Entries  []model.Entry `json:"entries"`
	Complete bool          `json:"complete"`
}

type scoredEntry struct {
	entry model.Entry
	score int
}

// FuzzyScore 对“名称”和“相对路径”分别计算子序列模糊匹配得分：
//   - 名称命中权重更高（×3 + 100），并且前缀/子串命中额外加分；
//   - 仅路径命中时使用路径得分；
//   - 查询为空或超过 256 个 rune 时直接不匹配。
func FuzzyScore(query, name, relativePath string) (int, bool) {
	queryRunes := []rune(strings.ToLower(strings.TrimSpace(query)))
	if len(queryRunes) == 0 || len(queryRunes) > 256 {
		return 0, false
	}
	nameRunes := []rune(strings.ToLower(name))
	pathRunes := []rune(strings.ToLower(filepath.ToSlash(relativePath)))
	nameScore, ok := subsequenceScore(queryRunes, nameRunes)
	pathScore, pathOK := subsequenceScore(queryRunes, pathRunes)
	if !ok && !pathOK {
		return 0, false
	}
	score := pathScore
	if ok {
		score = nameScore*3 + 100
		lowerName := strings.ToLower(name)
		lowerQuery := strings.ToLower(strings.TrimSpace(query))
		if strings.HasPrefix(lowerName, lowerQuery) {
			score += 200
		} else if strings.Contains(lowerName, lowerQuery) {
			score += 100
		}
	}
	return score, true
}

// subsequenceScore 计算 query 作为 candidate 子序列的得分。
// 连续匹配、词首/分隔符后匹配会加分，长候选串略微减分；
// 全部 query 字符匹配完成即返回成功，否则返回 false。
func subsequenceScore(query, candidate []rune) (int, bool) {
	if len(query) == 0 || len(candidate) == 0 {
		return 0, false
	}
	queryIndex := 0
	previous := -2
	score := 0
	for index, char := range candidate {
		if char != query[queryIndex] {
			continue
		}
		score += 10
		if previous == index-1 {
			score += 8
		}
		if index == 0 || unicode.IsSpace(candidate[index-1]) || strings.ContainsRune("/._-（(", candidate[index-1]) {
			score += 6
		}
		previous = index
		queryIndex++
		if queryIndex == len(query) {
			return score - len(candidate)/32, true
		}
	}
	return 0, false
}

// GlobalSearch 从管理根目录开始递归做全局模糊搜索，通过 emit 分批次流式返回结果。
// limit 默认与上限均为 100；查询超过 256 个 rune 时返回错误。
// 调用方可通过 ctx 取消搜索，并被外层 HTTP 处理器限制为 15 秒超时。
func (s *Store) GlobalSearch(ctx context.Context, query string, limit int, emit func(FuzzyBatch) error) error {
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	if len([]rune(strings.TrimSpace(query))) > 256 {
		return errors.New("全局搜索查询过长")
	}
	return s.fuzzySearch(ctx, ".", query, limit, emit)
}

// fuzzySearch 在 base 目录内递归遍历，维护按得分排序、长度为 limit 的候选集，
// 并周期性通过 emit 推送当前批次；遍历结束推送 Complete=true 的最终批次。
// 遍历中拒绝符号链接、限制深度 256，并在每批读取与每个条目处检查 ctx，
// 防止目录树异常或请求取消后继续占用资源。
func (s *Store) fuzzySearch(ctx context.Context, base, query string, limit int, emit func(FuzzyBatch) error) error {
	query = strings.TrimSpace(query)
	if query == "" {
		return emit(FuzzyBatch{Entries: []model.Entry{}, Complete: true})
	}
	top := make([]scoredEntry, 0, limit)
	lastEmit := time.Now()
	add := func(entry model.Entry, score int) {
		position := sort.Search(len(top), func(i int) bool { return top[i].score < score })
		if len(top) == limit && position == limit {
			return
		}
		top = append(top, scoredEntry{})
		copy(top[position+1:], top[position:])
		top[position] = scoredEntry{entry: entry, score: score}
		if len(top) > limit {
			top = top[:limit]
		}
	}
	send := func(complete bool) error {
		entries := make([]model.Entry, len(top))
		for i := range top {
			entries[i] = top[i].entry
		}
		return emit(FuzzyBatch{Entries: entries, Complete: complete})
	}
	var walk func(string, int) error
	walk = func(directory string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if depth > 256 {
			return nil
		}
		dir, err := s.tree.Open(directory)
		if err != nil {
			return nil
		}
		defer dir.Close()
		for {
			items, readErr := dir.ReadDir(128)
			for _, item := range items {
				if err := ctx.Err(); err != nil {
					return err
				}
				if item.Type()&os.ModeSymlink != 0 {
					continue
				}
				clean := filepath.Join(directory, item.Name())
				relative, err := s.Relative(filepath.Join(s.root, clean))
				if err != nil {
					continue
				}
				if score, ok := FuzzyScore(query, item.Name(), relative); ok {
					info, err := s.tree.Stat(clean)
					if err == nil {
						add(model.Entry{Name: item.Name(), Path: relative, Directory: info.IsDir(), Size: info.Size(), ModTime: info.ModTime(), MIME: fileMIME(item.Name(), info.IsDir())}, score)
					}
				}
				if item.IsDir() {
					if err := walk(clean, depth+1); err != nil {
						return err
					}
				}
				if time.Since(lastEmit) >= 150*time.Millisecond && len(top) > 0 {
					if err := send(false); err != nil {
						return err
					}
					lastEmit = time.Now()
				}
			}
			if readErr == io.EOF {
				return nil
			}
			if readErr != nil {
				return nil
			}
			if len(items) == 0 {
				return nil
			}
		}
	}
	if err := walk(base, 0); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return send(false)
		}
		return err
	}
	return send(true)
}
