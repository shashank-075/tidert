package service

import (
	"encoding/json"
	"net/http"
	"time"
)

const (
	linkCodeLasts    = 15 * time.Minute
	linkCodeLastsMax = 24 * time.Hour
)

func (s *Service) channelRoutes(m *http.ServeMux) {
	webhook := func(w http.ResponseWriter, r *http.Request) {
		s.plugins.ServeWebhook(w, r, r.PathValue("instance"), r.PathValue("path"))
	}
	m.HandleFunc("/channels/{instance}", webhook)
	m.HandleFunc("/channels/{instance}/{path...}", webhook)
	m.Handle("POST /ops/channels/refresh", withOpsAuth(s.cfg.OpsToken, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.plugins.Refresh()
		w.WriteHeader(http.StatusAccepted)
	})))
	m.Handle("POST /ops/channels/{instance}/link-codes", withOpsAuth(s.cfg.OpsToken, http.HandlerFunc(s.newLinkCode)))
}

func (s *Service) newLinkCode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID           string `json:"user_id"`
		ExpiresInSeconds int    `json:"expires_in_seconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil || in.UserID == "" {
		http.Error(w, "user_id is required", http.StatusBadRequest)
		return
	}
	lasts := linkCodeLasts
	if in.ExpiresInSeconds > 0 {
		lasts = min(time.Duration(in.ExpiresInSeconds)*time.Second, linkCodeLastsMax)
	}
	code, err := s.plugins.NewCode(r.Context(), r.PathValue("instance"), in.UserID, lasts)
	if err != nil {
		s.log.Warn("background: link code not created", "err", err.Error())
		http.Error(w, "the code could not be created", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, map[string]any{"code": code, "expires_in_seconds": int(lasts.Seconds())})
}
