package appearance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	stateFileName = "state.json"
	currentDir    = "backgrounds/current"
	historyDir    = "backgrounds/history"
	brandingDir   = "branding"
)

// Manager 串行执行所有外观变更。dir 为空时只在内存中运行，与设置管理器的
// 无配置文件模式一致；正式运行时目录位于配置目录的 appearance 子目录。
type Manager struct {
	mu    sync.Mutex
	dir   string
	state State
	files map[string][]byte
}

// NewManager 读取状态并验证引用的文件。状态损坏时会隔离状态文件并使用默认值，
// 但不会自动删除无法确认归属的图片。
func NewManager(dir string) (*Manager, error) {
	manager := &Manager{dir: dir, state: Defaults()}
	if dir == "" {
		manager.files = make(map[string][]byte)
	}
	var loadErr error
	if dir != "" {
		loadErr = manager.load()
	}
	manager.cleanupTemporaryFiles()
	return manager, loadErr
}

func (m *Manager) load() error {
	data, err := os.ReadFile(filepath.Join(m.dir, stateFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var value State
	if err := decodeStrict(data, &value); err != nil {
		m.quarantineState()
		return errors.New("外观状态文件损坏，已使用默认值")
	}
	if err := validateState(value); err != nil {
		m.quarantineState()
		return fmt.Errorf("外观状态无效，已使用默认值：%w", err)
	}
	value.History = append([]Asset{}, value.History...)
	m.state = value
	changed, err := m.dropMissingReferences()
	if err != nil {
		return err
	}
	if changed {
		if err := m.saveStateLocked(m.state); err != nil {
			return err
		}
	}
	return nil
}

func decodeStrict(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("包含额外内容")
	}
	return nil
}

func (m *Manager) quarantineState() {
	path := filepath.Join(m.dir, stateFileName)
	target := path + ".corrupt-" + time.Now().UTC().Format("20060102T150405.000000000")
	if err := os.Rename(path, target); err != nil {
		slog.Warn("无法隔离损坏的外观状态文件", "error", err)
	}
}

// dropMissingReferences 清理已经丢失文件的引用，并恢复与可用图片一致的模式。
func (m *Manager) dropMissingReferences() (bool, error) {
	changed := false
	if m.state.Current != nil {
		exists, err := m.assetExists(currentPath(*m.state.Current))
		if err != nil {
			return false, err
		}
		if !exists {
			m.state.Current = nil
			changed = true
		}
	}
	if len(m.state.History) > 0 {
		kept := make([]Asset, 0, len(m.state.History))
		for _, item := range m.state.History {
			ok, err := m.assetExists(historyPath(item))
			if err != nil {
				return false, err
			}
			if !ok {
				changed = true
				continue
			}
			kept = append(kept, item)
		}
		m.state.History = kept
	}
	for _, slot := range []string{SlotSiteLogo, SlotAppIcon} {
		item := brandingAsset(m.state.Branding, slot)
		if item == nil {
			continue
		}
		ok, err := m.assetExists(brandingPath(slot, *item))
		if err != nil {
			return false, err
		}
		if !ok {
			setBrandingAsset(&m.state.Branding, slot, nil)
			changed = true
		}
	}
	if m.state.Mode == ModeImage && m.state.Current == nil {
		m.state.Mode = ModeDefault
		changed = true
	}
	if m.state.Mode == ModeCarousel && m.state.API.URL == "" {
		m.state.Mode = ModeDefault
		changed = true
	}
	return changed, nil
}

func (m *Manager) cleanupTemporaryFiles() {
	if m.dir == "" {
		return
	}
	_ = filepath.WalkDir(m.dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("无法清理外观临时文件", "error", err)
			}
		}
		return nil
	})
}

// State 返回当前状态的副本。
func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneState(m.state)
}

// APIURL 返回当前 API 地址快照。
func (m *Manager) APIURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.API.URL
}

// Patch 修改配置字段。模式与来源必须在合并后仍然有效。
func (m *Manager) Patch(patch Patch) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.state
	next := cloneState(old)
	if patch.APIURL != nil {
		next.API.URL = strings.TrimSpace(*patch.APIURL)
		if next.API.URL != "" {
			if _, err := validateRemoteURL(next.API.URL); err != nil {
				return State{}, badRequest("API 地址必须是有效的 HTTPS 地址")
			}
		}
	}
	if patch.IntervalSeconds != nil {
		next.API.IntervalSeconds = *patch.IntervalSeconds
	}
	if patch.Autoplay != nil {
		next.API.Autoplay = *patch.Autoplay
	}
	if patch.Mode != nil {
		next.Mode = *patch.Mode
	}
	created := make([]string, 0, 1)
	if patch.HistoryEnabled != nil && *patch.HistoryEnabled != old.HistoryEnabled {
		next.HistoryEnabled = *patch.HistoryEnabled
		if *patch.HistoryEnabled {
			if next.Current != nil {
				entry := *next.Current
				entry.UsedAt = time.Now().UTC()
				next.History = append([]Asset{entry}, withoutAsset(next.History, entry.ID)...)
				next.History = trimHistory(next.History)
				data, err := m.readAssetLocked(currentPath(*next.Current))
				if err != nil {
					if errors.Is(err, os.ErrNotExist) {
						return State{}, clientError(404, "当前背景图片不存在")
					}
					return State{}, err
				}
				createdFlag, err := m.ensureAssetLocked(historyPath(entry), data)
				if err != nil {
					return State{}, err
				}
				if createdFlag {
					created = append(created, historyPath(entry))
				}
			}
		} else {
			next.History = []Asset{}
		}
	}
	if err := validateState(next); err != nil {
		m.rollbackCreatedLocked(created)
		return State{}, badRequest(err.Error())
	}
	if err := m.saveStateLocked(next); err != nil {
		m.rollbackCreatedLocked(created)
		return State{}, err
	}
	m.state = next
	m.removeUnusedAssetsLocked(old, next)
	return cloneState(m.state), nil
}

// ApplyImage 将上传或确认的图片设为当前图，并在历史开启时保留历史副本。
func (m *Manager) ApplyImage(data []byte) (State, error) {
	contentType, err := ValidateBackgroundImage(data)
	if err != nil {
		return State{}, err
	}
	return m.applyImage(data, contentType)
}

func (m *Manager) applyImage(data []byte, contentType string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.state
	now := time.Now().UTC()
	record := Asset{ID: contentID(data), ContentType: contentType, UsedAt: now}
	next := cloneState(old)
	next.Mode = ModeImage
	next.Current = &Asset{ID: record.ID, ContentType: record.ContentType, UsedAt: now}
	if next.HistoryEnabled {
		history := append([]Asset{record}, withoutAsset(old.History, record.ID)...)
		next.History = trimHistory(history)
	} else {
		next.History = []Asset{}
	}
	if err := validateState(next); err != nil {
		return State{}, badRequest(err.Error())
	}
	created := make([]string, 0, 2)
	location := currentPath(*next.Current)
	ok, err := m.ensureAssetLocked(location, data)
	if err != nil {
		return State{}, err
	}
	if ok {
		created = append(created, location)
	}
	if next.HistoryEnabled {
		location = historyPath(record)
		ok, err = m.ensureAssetLocked(location, data)
		if err != nil {
			m.rollbackCreatedLocked(created)
			return State{}, err
		}
		if ok {
			created = append(created, location)
		}
	}
	if err := m.saveStateLocked(next); err != nil {
		m.rollbackCreatedLocked(created)
		return State{}, err
	}
	m.state = next
	m.removeUnusedAssetsLocked(old, next)
	return cloneState(m.state), nil
}

// ApplyHistory 将已有历史图片设为当前图，并更新其最近使用时间。
func (m *Manager) ApplyHistory(id string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	index := historyIndex(m.state.History, id)
	if index < 0 {
		return State{}, clientError(404, "背景图片不存在")
	}
	old := m.state
	record := old.History[index]
	data, err := m.readAssetLocked(historyPath(record))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return State{}, clientError(404, "背景图片不存在")
		}
		return State{}, err
	}
	now := time.Now().UTC()
	record.UsedAt = now
	next := cloneState(old)
	remaining := append([]Asset{}, old.History[:index]...)
	remaining = append(remaining, old.History[index+1:]...)
	next.History = append([]Asset{record}, remaining...)
	next.Mode = ModeImage
	next.Current = &Asset{ID: record.ID, ContentType: record.ContentType, UsedAt: now}
	created := make([]string, 0, 1)
	location := currentPath(*next.Current)
	ok, err := m.ensureAssetLocked(location, data)
	if err != nil {
		return State{}, err
	}
	if ok {
		created = append(created, location)
	}
	if err := m.saveStateLocked(next); err != nil {
		m.rollbackCreatedLocked(created)
		return State{}, err
	}
	m.state = next
	m.removeUnusedAssetsLocked(old, next)
	return cloneState(m.state), nil
}

// DeleteHistory 从历史中移除一张图片，不改变当前背景。
func (m *Manager) DeleteHistory(id string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	index := historyIndex(m.state.History, id)
	if index < 0 {
		return State{}, clientError(404, "背景图片不存在")
	}
	old := m.state
	next := cloneState(old)
	next.History = append(append([]Asset{}, old.History[:index]...), old.History[index+1:]...)
	if err := m.saveStateLocked(next); err != nil {
		return State{}, err
	}
	m.state = next
	m.removeUnusedAssetsLocked(old, next)
	return cloneState(m.state), nil
}

// UploadBrand 保存网站图标或应用图标。
func (m *Manager) UploadBrand(slot string, data []byte) (State, error) {
	if !validSlot(slot) {
		return State{}, badRequest("品牌图标类型无效")
	}
	contentType, err := ValidateBrandImage(data)
	if err != nil {
		return State{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.state
	record := Asset{ID: contentID(data), ContentType: contentType, UsedAt: time.Now().UTC()}
	next := cloneState(old)
	setBrandingAsset(&next.Branding, slot, &record)
	location := brandingPath(slot, record)
	created := make([]string, 0, 1)
	ok, err := m.ensureAssetLocked(location, data)
	if err != nil {
		return State{}, err
	}
	if ok {
		created = append(created, location)
	}
	if err := m.saveStateLocked(next); err != nil {
		m.rollbackCreatedLocked(created)
		return State{}, err
	}
	m.state = next
	m.removeUnusedAssetsLocked(old, next)
	return cloneState(m.state), nil
}

// DeleteBrand 恢复单个品牌槽位的默认显示。
func (m *Manager) DeleteBrand(slot string) (State, error) {
	if !validSlot(slot) {
		return State{}, badRequest("品牌图标类型无效")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.state
	if brandingAsset(old.Branding, slot) == nil {
		return cloneState(old), nil
	}
	next := cloneState(old)
	setBrandingAsset(&next.Branding, slot, nil)
	if err := m.saveStateLocked(next); err != nil {
		return State{}, err
	}
	m.state = next
	m.removeUnusedAssetsLocked(old, next)
	return cloneState(m.state), nil
}

// Reset 恢复外观默认值，但保留历史列表及历史开关，避免“恢复默认”意外清空用户内容。
func (m *Manager) Reset() (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.state
	next := Defaults()
	next.HistoryEnabled = old.HistoryEnabled
	next.History = append([]Asset{}, old.History...)
	if err := m.saveStateLocked(next); err != nil {
		return State{}, err
	}
	m.state = next
	m.removeUnusedAssetsLocked(old, next)
	return cloneState(m.state), nil
}

// ReadCurrent 返回当前背景图字节及记录。
func (m *Manager) ReadCurrent() (Asset, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Current == nil {
		return Asset{}, nil, clientError(404, "背景图片不存在")
	}
	record := *m.state.Current
	data, err := m.readAssetLocked(currentPath(record))
	return m.assetReadResult(record, data, err)
}

// ReadHistory 返回指定历史图片。
func (m *Manager) ReadHistory(id string) (Asset, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	index := historyIndex(m.state.History, id)
	if index < 0 {
		return Asset{}, nil, clientError(404, "背景图片不存在")
	}
	record := m.state.History[index]
	data, err := m.readAssetLocked(historyPath(record))
	return m.assetReadResult(record, data, err)
}

// ReadBrand 返回指定品牌图标。
func (m *Manager) ReadBrand(slot string) (Asset, []byte, error) {
	if !validSlot(slot) {
		return Asset{}, nil, clientError(404, "品牌图标不存在")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	record := brandingAsset(m.state.Branding, slot)
	if record == nil {
		return Asset{}, nil, clientError(404, "品牌图标不存在")
	}
	data, err := m.readAssetLocked(brandingPath(slot, *record))
	return m.assetReadResult(*record, data, err)
}

func (m *Manager) assetReadResult(record Asset, data []byte, err error) (Asset, []byte, error) {
	if err == nil {
		return record, data, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return Asset{}, nil, clientError(404, "图片不存在")
	}
	return Asset{}, nil, err
}

func (m *Manager) ensureAssetLocked(rel string, data []byte) (bool, error) {
	if m.dir == "" {
		if _, exists := m.files[rel]; exists {
			return false, nil
		}
		m.files[rel] = append([]byte(nil), data...)
		return true, nil
	}
	target := m.absolute(rel)
	if _, err := os.Stat(target); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return false, err
	}
	if err := writeAtomic(target, data); err != nil {
		return false, err
	}
	return true, nil
}

func (m *Manager) assetExists(rel string) (bool, error) {
	if m.dir == "" {
		_, exists := m.files[rel]
		return exists, nil
	}
	_, err := os.Stat(m.absolute(rel))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (m *Manager) readAssetLocked(rel string) ([]byte, error) {
	if m.dir == "" {
		data, exists := m.files[rel]
		if !exists {
			return nil, os.ErrNotExist
		}
		return append([]byte(nil), data...), nil
	}
	return os.ReadFile(m.absolute(rel))
}

func (m *Manager) removeAssetLocked(rel string) error {
	if m.dir == "" {
		delete(m.files, rel)
		return nil
	}
	if err := os.Remove(m.absolute(rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *Manager) rollbackCreatedLocked(paths []string) {
	for index := len(paths) - 1; index >= 0; index-- {
		if err := m.removeAssetLocked(paths[index]); err != nil {
			slog.Warn("无法回滚外观图片文件", "error", err)
		}
	}
}

func (m *Manager) removeUnusedAssetsLocked(old, next State) {
	oldPaths := referencedPaths(old)
	for location := range referencedPaths(next) {
		delete(oldPaths, location)
	}
	for location := range oldPaths {
		if err := m.removeAssetLocked(location); err != nil {
			slog.Warn("无法清理已移除的外观图片", "error", err)
		}
	}
}

func (m *Manager) saveStateLocked(value State) error {
	if m.dir == "" {
		return nil
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(m.dir, stateFileName), data)
}

func writeAtomic(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func (m *Manager) absolute(rel string) string {
	return filepath.Join(m.dir, filepath.FromSlash(rel))
}

func currentPath(asset Asset) string {
	return assetPath(currentDir, asset)
}

func historyPath(asset Asset) string {
	return assetPath(historyDir, asset)
}

func brandingPath(slot string, asset Asset) string {
	return assetPath(brandingDir+"/"+slot, asset)
}

func assetPath(dir string, asset Asset) string {
	return dir + "/" + asset.ID + "." + contentExtension(asset.ContentType)
}

func referencedPaths(value State) map[string]struct{} {
	paths := make(map[string]struct{}, len(value.History)+3)
	if value.Current != nil {
		paths[currentPath(*value.Current)] = struct{}{}
	}
	for _, item := range value.History {
		paths[historyPath(item)] = struct{}{}
	}
	for _, slot := range []string{SlotSiteLogo, SlotAppIcon} {
		if item := brandingAsset(value.Branding, slot); item != nil {
			paths[brandingPath(slot, *item)] = struct{}{}
		}
	}
	return paths
}

func historyIndex(history []Asset, id string) int {
	for index, item := range history {
		if item.ID == id {
			return index
		}
	}
	return -1
}

func withoutAsset(history []Asset, id string) []Asset {
	result := make([]Asset, 0, len(history))
	for _, item := range history {
		if item.ID != id {
			result = append(result, item)
		}
	}
	return result
}

func trimHistory(history []Asset) []Asset {
	if len(history) > MaxHistory {
		history = history[:MaxHistory]
	}
	if history == nil {
		return []Asset{}
	}
	return history
}

func brandingAsset(branding Branding, slot string) *Asset {
	switch slot {
	case SlotSiteLogo:
		return branding.SiteLogo
	case SlotAppIcon:
		return branding.AppIcon
	default:
		return nil
	}
}

func setBrandingAsset(branding *Branding, slot string, asset *Asset) {
	switch slot {
	case SlotSiteLogo:
		branding.SiteLogo = asset
	case SlotAppIcon:
		branding.AppIcon = asset
	}
}
