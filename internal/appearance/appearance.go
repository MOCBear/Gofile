// Package appearance 管理背景图、历史背景和站点品牌图片。
//
// 背景与品牌资源保存在配置文件旁的独立目录中，通过经过鉴权的 HTTP 接口
// 提供给浏览器；主题、遮罩和模糊等纯浏览端效果不在此包中保存。
package appearance

import (
	"errors"
	"net/http"
	"time"
)

const (
	Version = 1

	MaxHistory = 10

	MaxBackgroundBytes  = 10 << 20
	MaxBrandImageBytes  = 2 << 20
	MaxBackgroundSide   = 8192
	MaxBackgroundPixels = 40_000_000
	MaxBrandSide        = 4096
	MaxBrandPixels      = 16_000_000

	DefaultCarouselInterval = 60
	MinCarouselInterval     = 15
	MaxCarouselInterval     = 600
)

const (
	ModeDefault  = "default"
	ModeAurora   = "aurora"
	ModeGrid     = "grid"
	ModeImage    = "image"
	ModeCarousel = "carousel"
	SlotSiteLogo = "site-logo"
	SlotAppIcon  = "app-icon"
	ContentPNG   = "image/png"
	ContentJPEG  = "image/jpeg"
	ContentWebP  = "image/webp"
)

// ClientError 是可直接展示给客户端的受控错误。详细信息不能携带密钥或文件路径。
type ClientError struct {
	Status  int
	Message string
}

func (e *ClientError) Error() string { return e.Message }

func clientError(status int, message string) error {
	return &ClientError{Status: status, Message: message}
}

// Asset 描述一张已保存的图片；文件位置由记录类型与内容类型推导，不对外暴露。
type Asset struct {
	ID          string    `json:"id"`
	ContentType string    `json:"contentType"`
	UsedAt      time.Time `json:"usedAt,omitempty"`
}

// APIConfig 是背景图 API 的来源与轮播配置。URL 可能包含查询形式的密钥，
// 因此只能通过受鉴权的状态接口读取，也不能写进日志。
type APIConfig struct {
	URL             string `json:"url"`
	IntervalSeconds int    `json:"intervalSeconds"`
	Autoplay        bool   `json:"autoplay"`
}

// Branding 保存两个独立品牌图片槽位。
type Branding struct {
	SiteLogo *Asset `json:"siteLogo"`
	AppIcon  *Asset `json:"appIcon"`
}

// State 是持久化的外观状态。当前图是可独立于历史开关保存的一张图片；
// 历史条目始终按最近使用时间倒序排列。
type State struct {
	Version        int       `json:"version"`
	Mode           string    `json:"mode"`
	API            APIConfig `json:"api"`
	HistoryEnabled bool      `json:"historyEnabled"`
	Current        *Asset    `json:"current"`
	History        []Asset   `json:"history"`
	Branding       Branding  `json:"branding"`
}

// Patch 只修改明确提供的字段。字段指针用于区分“未修改”和零值。
type Patch struct {
	Mode            *string `json:"mode,omitempty"`
	APIURL          *string `json:"apiUrl,omitempty"`
	IntervalSeconds *int    `json:"intervalSeconds,omitempty"`
	Autoplay        *bool   `json:"autoplay,omitempty"`
	HistoryEnabled  *bool   `json:"historyEnabled,omitempty"`
}

// Defaults 返回首次使用时的安全默认值。
func Defaults() State {
	return State{
		Version:        Version,
		Mode:           ModeDefault,
		API:            APIConfig{IntervalSeconds: DefaultCarouselInterval, Autoplay: true},
		HistoryEnabled: true,
		History:        []Asset{},
	}
}

func validMode(mode string) bool {
	switch mode {
	case ModeDefault, ModeAurora, ModeGrid, ModeImage, ModeCarousel:
		return true
	default:
		return false
	}
}

func validContentType(value string) bool {
	switch value {
	case ContentPNG, ContentJPEG, ContentWebP:
		return true
	default:
		return false
	}
}

func validSlot(slot string) bool {
	return slot == SlotSiteLogo || slot == SlotAppIcon
}

func validAsset(asset Asset, needTime bool) bool {
	if len(asset.ID) != 32 || !validContentType(asset.ContentType) {
		return false
	}
	for _, char := range asset.ID {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return !needTime || !asset.UsedAt.IsZero()
}

func validateState(value State) error {
	if value.Version != Version {
		return errors.New("外观状态版本不受支持")
	}
	if !validMode(value.Mode) {
		return errors.New("背景模式无效")
	}
	if value.API.URL != "" {
		if _, err := validateRemoteURL(value.API.URL); err != nil {
			return errors.New("API 地址无效")
		}
	}
	if value.API.IntervalSeconds < MinCarouselInterval || value.API.IntervalSeconds > MaxCarouselInterval {
		return errors.New("轮播间隔超出范围")
	}
	if value.Mode == ModeCarousel && value.API.URL == "" {
		return errors.New("轮播缺少 API 地址")
	}
	if value.Mode == ModeImage && value.Current == nil {
		return errors.New("图片背景缺少当前图片")
	}
	if value.Current != nil && !validAsset(*value.Current, false) {
		return errors.New("当前图片记录无效")
	}
	if !value.HistoryEnabled && len(value.History) > 0 {
		return errors.New("历史关闭时仍存在历史记录")
	}
	if len(value.History) > MaxHistory {
		return errors.New("历史背景超过上限")
	}
	seen := make(map[string]struct{}, len(value.History))
	for _, asset := range value.History {
		if !validAsset(asset, true) {
			return errors.New("历史图片记录无效")
		}
		if _, exists := seen[asset.ID]; exists {
			return errors.New("历史图片记录重复")
		}
		seen[asset.ID] = struct{}{}
	}
	if value.Branding.SiteLogo != nil && !validAsset(*value.Branding.SiteLogo, false) {
		return errors.New("网站图标记录无效")
	}
	if value.Branding.AppIcon != nil && !validAsset(*value.Branding.AppIcon, false) {
		return errors.New("应用图标记录无效")
	}
	return nil
}

func cloneState(value State) State {
	result := value
	if value.Current != nil {
		current := *value.Current
		result.Current = &current
	}
	result.History = append([]Asset{}, value.History...)
	if value.Branding.SiteLogo != nil {
		logo := *value.Branding.SiteLogo
		result.Branding.SiteLogo = &logo
	}
	if value.Branding.AppIcon != nil {
		icon := *value.Branding.AppIcon
		result.Branding.AppIcon = &icon
	}
	return result
}

func badRequest(message string) error {
	return clientError(http.StatusBadRequest, message)
}
