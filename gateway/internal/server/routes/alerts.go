package routes

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/tidert/tidert/gateway/internal/alerts"
)

// AlertsHandler serves the alert rules, their channels and the
// notifications sent, under /admin/alerts.
type AlertsHandler struct {
	Engine        *alerts.Engine
	TracesEnabled bool
	RequireAdmin  func(w http.ResponseWriter, r *http.Request) bool
}

// OnlyAdmins lets administrators through.
func (h *AlertsHandler) OnlyAdmins(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.RequireAdmin == nil || h.RequireAdmin(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

func alertError(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, alerts.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no such "+what))
	case errors.Is(err, alerts.ErrInUse):
		writeJSON(w, http.StatusConflict, errPayload("in_use", "rules still send to this channel: delete them or move them to another channel first"))
	case errors.Is(err, alerts.ErrNoCipher):
		writeJSON(w, http.StatusServiceUnavailable, errPayload("no_master_key", "channels keep their URL or token encrypted: set TIDE_GATEWAY_MASTER_KEY on the gateway first"))
	case errors.Is(err, alerts.ErrBadRule), errors.Is(err, alerts.ErrBadTarget):
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", err.Error()))
	default:
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not "+what))
	}
}

func idParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(pathParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "the id is a positive number"))
		return 0, false
	}
	return id, true
}

func decodeStrict(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "the body is not valid: "+err.Error()))
		return false
	}
	return true
}

// Overview returns every rule with its state, the channels and whether the
// gateway checks them.
func (h *AlertsHandler) Overview(w http.ResponseWriter, r *http.Request) {
	rules, err := h.Engine.Store.Rules(r.Context(), false)
	if err != nil {
		alertError(w, err, "read the rules")
		return
	}
	channels, err := h.Engine.Store.Channels(r.Context())
	if err != nil {
		alertError(w, err, "read the channels")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rules":            rules,
		"channels":         channels,
		"interval_seconds": int(h.Engine.Interval.Seconds()),
		"can_add_channels": h.Engine.Store.CanStoreSecrets(),
		"traces_enabled":   h.TracesEnabled,
		"dashboard_linked": h.Engine.DashboardURL != "",
	})
}

type channelBody struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Secret string `json:"secret"`
}

func (h *AlertsHandler) AddChannel(w http.ResponseWriter, r *http.Request) {
	var b channelBody
	if !decodeStrict(w, r, &b) {
		return
	}
	c, err := h.Engine.Store.AddChannel(r.Context(), alerts.Channel{Name: b.Name, Kind: b.Kind, Target: b.Target}, b.Secret)
	if err != nil {
		alertError(w, err, "save the channel")
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (h *AlertsHandler) DeleteChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := h.Engine.Store.DeleteChannel(r.Context(), id); err != nil {
		alertError(w, err, "channel")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// TestChannel sends a test message and answers with what the channel said.
func (h *AlertsHandler) TestChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	err := h.Engine.TestChannel(r.Context(), id)
	switch {
	case errors.Is(err, alerts.ErrNotFound), errors.Is(err, alerts.ErrNoCipher):
		alertError(w, err, "channel")
	case err != nil:
		writeJSON(w, http.StatusOK, map[string]any{"delivered": false, "error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"delivered": true})
	}
}

type ruleBody struct {
	Name          *string  `json:"name"`
	Kind          *string  `json:"kind"`
	Threshold     *float64 `json:"threshold"`
	WindowMinutes *int     `json:"window_minutes"`
	AppID         *string  `json:"app_id"`
	ChannelID     *int64   `json:"channel_id"`
	RepeatMinutes *int     `json:"repeat_minutes"`
	Enabled       *bool    `json:"enabled"`
}

func (b ruleBody) onto(r alerts.Rule) alerts.Rule {
	if b.Name != nil {
		r.Name = *b.Name
	}
	if b.Kind != nil {
		r.Kind = *b.Kind
	}
	if b.Threshold != nil {
		r.Threshold = *b.Threshold
	}
	if b.WindowMinutes != nil {
		r.WindowMinutes = *b.WindowMinutes
	}
	if b.AppID != nil {
		r.AppID = *b.AppID
	}
	if b.ChannelID != nil {
		r.ChannelID = *b.ChannelID
	}
	if b.RepeatMinutes != nil {
		r.RepeatMinutes = *b.RepeatMinutes
	}
	if b.Enabled != nil {
		r.Enabled = *b.Enabled
	}
	return r
}

func (h *AlertsHandler) AddRule(w http.ResponseWriter, r *http.Request) {
	var b ruleBody
	if !decodeStrict(w, r, &b) {
		return
	}
	rule, err := h.Engine.Store.AddRule(r.Context(), b.onto(alerts.Rule{Enabled: true}))
	if err != nil {
		alertError(w, err, "save the rule")
		return
	}
	writeJSON(w, http.StatusCreated, rule)
}

// UpdateRule changes the fields the body names and keeps the others.
func (h *AlertsHandler) UpdateRule(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var b ruleBody
	if !decodeStrict(w, r, &b) {
		return
	}
	cur, err := h.Engine.Store.Rule(r.Context(), id)
	if err != nil {
		alertError(w, err, "rule")
		return
	}
	rule, err := h.Engine.Store.UpdateRule(r.Context(), b.onto(cur))
	if err != nil {
		alertError(w, err, "rule")
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (h *AlertsHandler) DeleteRule(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := h.Engine.Store.DeleteRule(r.Context(), id); err != nil {
		alertError(w, err, "rule")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CheckRule checks one rule now, notifying like the background check would,
// and answers with its new state.
func (h *AlertsHandler) CheckRule(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	rule, err := h.Engine.Store.Rule(r.Context(), id)
	if err != nil {
		alertError(w, err, "rule")
		return
	}
	if err := h.Engine.Check(r.Context(), rule); err != nil {
		alertError(w, err, "check the rule")
		return
	}
	rule, err = h.Engine.Store.Rule(r.Context(), id)
	if err != nil {
		alertError(w, err, "rule")
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

// Events lists the notifications sent, newest first, 50 a page.
func (h *AlertsHandler) Events(w http.ResponseWriter, r *http.Request) {
	limit, ok := mustLimit(w, r, 50, 200)
	if !ok {
		return
	}
	q := r.URL.Query()
	rule, _ := strconv.ParseInt(q.Get("rule_id"), 10, 64)
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	events, err := h.Engine.Store.Events(r.Context(), rule, before, limit+1)
	if err != nil {
		alertError(w, err, "read the notifications")
		return
	}
	out := map[string]any{"items": events}
	if len(events) > limit {
		out["items"] = events[:limit]
		out["next_before"] = strconv.FormatInt(events[limit-1].ID, 10)
	}
	writeJSON(w, http.StatusOK, out)
}
