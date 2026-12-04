package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"gorm.io/gorm/clause"

	"github.com/lonelyman0108/ferry/internal/ghnet"
	"github.com/lonelyman0108/ferry/internal/notify"
	"github.com/lonelyman0108/ferry/internal/store"
)

type networkSettingsView struct {
	ghnet.Config
	AdminURL string               `json:"admin_url"`
	Presets  []ghnet.MirrorPreset `json:"presets"`
}

type networkSettingsInput struct {
	ghnet.Config
	AdminURL *string `json:"admin_url,omitempty"`
}

type networkTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Target    string `json:"target"`
	Error     string `json:"error,omitempty"`
}

func (s *Server) githubClient(ctx context.Context, timeout time.Duration) (*http.Client, error) {
	box, _ := s.box()
	cfg, err := ghnet.LoadConfig(ctx, s.store().DB, box)
	if err != nil {
		cfg = ghnet.Config{Mode: ghnet.ModeDirect}
	}
	var baseRT http.RoundTripper
	if s.HTTP != nil {
		baseRT = s.HTTP.Transport
	}
	return ghnet.NewHTTPClient(cfg, timeout, baseRT)
}

func (s *Server) loadAdminURL(ctx context.Context) string {
	var row store.Setting
	if err := s.store().DB.WithContext(ctx).Where(map[string]any{"key": notify.SettingAdminURL}).First(&row).Error; err != nil {
		return ""
	}
	return notify.NormalizeAdminURL(row.Value)
}

func (s *Server) saveAdminURL(ctx context.Context, raw string) (string, error) {
	if err := notify.ValidateAdminURL(raw); err != nil {
		return "", err
	}
	normalized := notify.NormalizeAdminURL(raw)
	entry := store.Setting{Key: notify.SettingAdminURL, Value: normalized, UpdatedAt: s.now()}
	err := s.store().DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_at"}),
	}).Create(&entry).Error
	return normalized, err
}

func (s *Server) handleGetNetworkSettings(w http.ResponseWriter, r *http.Request) {
	box, err := s.box()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	cfg, err := ghnet.LoadConfig(r.Context(), s.store().DB, box)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, networkSettingsView{
		Config:   cfg.Masked(),
		AdminURL: s.loadAdminURL(r.Context()),
		Presets:  ghnet.Presets,
	})
}

func (s *Server) handleUpdateNetworkSettings(w http.ResponseWriter, r *http.Request) {
	var in networkSettingsInput
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.AdminURL != nil {
		if err := notify.ValidateAdminURL(*in.AdminURL); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	box, err := s.box()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	stored, err := ghnet.LoadConfig(r.Context(), s.store().DB, box)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	in.Config.ProxyURL = ghnet.ResolveProxyURL(in.Config.ProxyURL, stored.ProxyURL)
	if err := ghnet.SaveConfig(r.Context(), s.store().DB, box, in.Config); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	adminURL := s.loadAdminURL(r.Context())
	if in.AdminURL != nil {
		var saveErr error
		adminURL, saveErr = s.saveAdminURL(r.Context(), *in.AdminURL)
		if saveErr != nil {
			s.internalError(w, r, saveErr)
			return
		}
	}

	s.updateMu.Lock()
	s.update = nil
	s.updateMu.Unlock()

	s.audit(r, identityFrom(r.Context()).actor(), "settings.network_update", "settings:GitHub 网络", in.Config.Mode)
	writeJSON(w, http.StatusOK, networkSettingsView{
		Config:   in.Config.Masked(),
		AdminURL: adminURL,
		Presets:  ghnet.Presets,
	})
}

func (s *Server) handleTestNetworkSettings(w http.ResponseWriter, r *http.Request) {
	var in networkSettingsInput
	if !decodeJSON(w, r, &in) {
		return
	}
	box, err := s.box()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	stored, err := ghnet.LoadConfig(r.Context(), s.store().DB, box)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	in.Config.ProxyURL = ghnet.ResolveProxyURL(in.Config.ProxyURL, stored.ProxyURL)
	if err := in.Config.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var baseRT http.RoundTripper
	if s.HTTP != nil {
		baseRT = s.HTTP.Transport
	}
	client, err := ghnet.NewHTTPClient(in.Config, 8*time.Second, baseRT)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	target := s.networkTestURL
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	resp, err := client.Do(req)
	latency := time.Since(start).Milliseconds()
	res := networkTestResult{
		LatencyMs: latency,
		Target:    target,
	}
	if err != nil {
		res.Error = fmt.Sprintf("测试连接失败：%v", err)
		writeJSON(w, http.StatusOK, res)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		res.Error = fmt.Sprintf("测试连接失败：HTTP %d", resp.StatusCode)
		writeJSON(w, http.StatusOK, res)
		return
	}
	res.OK = true
	writeJSON(w, http.StatusOK, res)
}
