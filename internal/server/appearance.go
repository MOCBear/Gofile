package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"gofile/internal/appearance"
)

// backgroundFetcher 抽象远端取图，便于测试替换上游服务。
type backgroundFetcher interface {
	Fetch(context.Context, string) (appearance.Image, error)
}

type appearanceAssetView struct {
	ID          string     `json:"id"`
	ContentType string     `json:"contentType"`
	UsedAt      *time.Time `json:"usedAt,omitempty"`
	URL         string     `json:"url"`
}

type appearanceBrandingView struct {
	SiteLogo *appearanceAssetView `json:"siteLogo"`
	AppIcon  *appearanceAssetView `json:"appIcon"`
}

type appearanceLimitsView struct {
	History         int `json:"history"`
	BackgroundBytes int `json:"backgroundBytes"`
	BrandBytes      int `json:"brandBytes"`
}

type appearanceStateView struct {
	Mode           string                 `json:"mode"`
	API            appearance.APIConfig   `json:"api"`
	HistoryEnabled bool                   `json:"historyEnabled"`
	Current        *appearanceAssetView   `json:"current"`
	History        []appearanceAssetView  `json:"history"`
	Branding       appearanceBrandingView `json:"branding"`
	Limits         appearanceLimitsView   `json:"limits"`
}

func appearanceView(state appearance.State) appearanceStateView {
	view := appearanceStateView{
		Mode:           state.Mode,
		API:            state.API,
		HistoryEnabled: state.HistoryEnabled,
		History:        make([]appearanceAssetView, 0, len(state.History)),
		Limits: appearanceLimitsView{
			History:         appearance.MaxHistory,
			BackgroundBytes: appearance.MaxBackgroundBytes,
			BrandBytes:      appearance.MaxBrandImageBytes,
		},
	}
	if state.Current != nil {
		view.Current = currentAssetView(*state.Current)
	}
	for _, item := range state.History {
		view.History = append(view.History, historyAssetView(item))
	}
	if state.Branding.SiteLogo != nil {
		view.Branding.SiteLogo = brandAssetView(*state.Branding.SiteLogo, appearance.SlotSiteLogo)
	}
	if state.Branding.AppIcon != nil {
		view.Branding.AppIcon = brandAssetView(*state.Branding.AppIcon, appearance.SlotAppIcon)
	}
	return view
}

func baseAssetView(record appearance.Asset) appearanceAssetView {
	view := appearanceAssetView{ID: record.ID, ContentType: record.ContentType}
	if !record.UsedAt.IsZero() {
		used := record.UsedAt.UTC()
		view.UsedAt = &used
	}
	return view
}

func currentAssetView(record appearance.Asset) *appearanceAssetView {
	view := baseAssetView(record)
	view.URL = "/api/appearance/backgrounds/current"
	return &view
}

func historyAssetView(record appearance.Asset) appearanceAssetView {
	view := baseAssetView(record)
	view.URL = "/api/appearance/backgrounds/history/" + url.PathEscape(record.ID)
	return view
}

func brandAssetView(record appearance.Asset, slot string) *appearanceAssetView {
	view := baseAssetView(record)
	view.URL = "/api/appearance/branding/" + url.PathEscape(slot)
	return &view
}

func (s *Server) writeAppearanceState(w http.ResponseWriter, status int, state appearance.State) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, appearanceView(state))
}

func writeAppearanceError(w http.ResponseWriter, err error) {
	var public *appearance.ClientError
	if errors.As(err, &public) {
		if public.Status >= 500 {
			slog.Warn("外观取图失败", "error", public.Message)
		}
		writeJSON(w, public.Status, map[string]any{"error": public.Message})
		return
	}
	writeError(w, err, http.StatusInternalServerError)
}

func (s *Server) handleAppearance(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		s.writeAppearanceState(w, http.StatusOK, s.appearance.State())
	case http.MethodPatch:
		var patch appearance.Patch
		if !decodeJSON(w, r, &patch) {
			return
		}
		state, err := s.appearance.Patch(patch)
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		s.writeAppearanceState(w, http.StatusOK, state)
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) handleAppearanceReset(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	state, err := s.appearance.Reset()
	if err != nil {
		writeAppearanceError(w, err)
		return
	}
	s.writeAppearanceState(w, http.StatusOK, state)
}

func (s *Server) handleAppearanceFetch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	apiURL := s.appearance.APIURL()
	if apiURL == "" {
		writeAppearanceError(w, &appearance.ClientError{Status: http.StatusBadRequest, Message: "请先保存背景图片 API 地址"})
		return
	}
	if s.appearanceFetcher == nil {
		writeError(w, errors.New("取图器未初始化"), http.StatusInternalServerError)
		return
	}
	image, err := s.appearanceFetcher.Fetch(r.Context(), apiURL)
	if err != nil {
		writeAppearanceError(w, err)
		return
	}
	w.Header().Set("Content-Type", image.ContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(image.Data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(image.Data)
}

func (s *Server) handleAppearanceCurrent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		record, data, err := s.appearance.ReadCurrent()
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		serveAppearanceImage(w, r, record, data)
	case http.MethodPut:
		data, err := readAppearanceImage(w, r, appearance.MaxBackgroundBytes, "背景图片")
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		state, err := s.appearance.ApplyImage(data)
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		s.writeAppearanceState(w, http.StatusOK, state)
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) handleAppearanceHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		record, data, err := s.appearance.ReadHistory(id)
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		serveAppearanceImage(w, r, record, data)
	case http.MethodDelete:
		state, err := s.appearance.DeleteHistory(id)
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		s.writeAppearanceState(w, http.StatusOK, state)
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) handleAppearanceHistoryApply(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	state, err := s.appearance.ApplyHistory(r.PathValue("id"))
	if err != nil {
		writeAppearanceError(w, err)
		return
	}
	s.writeAppearanceState(w, http.StatusOK, state)
}

func (s *Server) handleAppearanceBranding(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	slot := r.PathValue("slot")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		record, data, err := s.appearance.ReadBrand(slot)
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		serveAppearanceImage(w, r, record, data)
	case http.MethodPut:
		data, err := readAppearanceImage(w, r, appearance.MaxBrandImageBytes, "品牌图片")
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		state, err := s.appearance.UploadBrand(slot, data)
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		s.writeAppearanceState(w, http.StatusOK, state)
	case http.MethodDelete:
		state, err := s.appearance.DeleteBrand(slot)
		if err != nil {
			writeAppearanceError(w, err)
			return
		}
		s.writeAppearanceState(w, http.StatusOK, state)
	default:
		methodNotAllowed(w)
	}
}

func serveAppearanceImage(w http.ResponseWriter, r *http.Request, record appearance.Asset, data []byte) {
	w.Header().Set("Content-Type", record.ContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}

// readAppearanceImage 读取受严格上限约束的原始图片请求体。请求的类型声明
// 不用于判断格式，实际格式由外观包按字节验证。
func readAppearanceImage(w http.ResponseWriter, r *http.Request, limit int, label string) ([]byte, error) {
	reader := http.MaxBytesReader(w, r.Body, int64(limit)+1)
	data, err := io.ReadAll(reader)
	if err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return nil, &appearance.ClientError{Status: http.StatusRequestEntityTooLarge, Message: label + "超过大小限制"}
		}
		return nil, err
	}
	if len(data) > limit {
		return nil, &appearance.ClientError{Status: http.StatusRequestEntityTooLarge, Message: label + "超过大小限制"}
	}
	if len(data) == 0 {
		return nil, &appearance.ClientError{Status: http.StatusBadRequest, Message: "图片内容为空"}
	}
	return data, nil
}
