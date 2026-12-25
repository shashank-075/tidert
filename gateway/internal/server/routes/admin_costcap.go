package routes

import (
	"encoding/json"
	"net/http"

	"github.com/tidert/tidert/gateway/internal/globalcost"
)

// AdminCostCapHandler wraps the global cost tracker for read/update
// via the admin API. Mounted under /admin/cost-cap.
//
// The dashboard uses these three endpoints to surface the org-wide
// spend ceiling: the value, the current spend, and whether the cap
// is currently being enforced. Without these endpoints the cap is a
// silent kill-switch — an operator only finds out it tripped when
// users report HTTP 402s.
type AdminCostCapHandler struct {
	*AdminHandler
	Tracker *globalcost.Tracker
}

// GetCostCap returns the current cap, period, period_start, and the
// running spend. Always returns 200 — when the tracker is disabled,
// cap_usd = 0 and the dashboard shows the "disabled" badge.
func (h *AdminCostCapHandler) GetCostCap(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	cap := h.Tracker.Cap()
	spent := h.Tracker.Spent()
	period := h.Tracker.Period()
	periodStart := h.Tracker.PeriodStart()
	usedPct := 0.0
	if cap > 0 {
		usedPct = (spent / cap) * 100
		if usedPct > 100 {
			usedPct = 100
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cap_usd":          cap,
		"spent_usd":        spent,
		"used_percent":     usedPct,
		"period":           string(period),
		"period_start":     periodStart.Format("2006-01-02T15:04:05Z"),
		"enforcement_on":   cap > 0,
		"would_block_next": cap > 0 && spent >= cap,
	})
}

type costCapUpdateReq struct {
	CapUSD float64 `json:"cap_usd"`
	Period string  `json:"period"` // "daily" or "monthly"
}

// PutCostCap sets the cap and (optionally) the period. Changing
// `period` resets the in-memory spent counter because the counting
// basis changes (a daily counter has no meaning against a monthly
// cap and vice versa); the underlying gateway_global_cost row table
// remains intact for historical analytics.
func (h *AdminCostCapHandler) PutCostCap(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.Tracker == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("not_configured", "cost tracker not wired"))
		return
	}
	var body costCapUpdateReq
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badJSON(w, err)
		return
	}
	if body.CapUSD < 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_value", "cap_usd must be >= 0 (0 disables enforcement)"))
		return
	}
	period := globalcost.ParsePeriod(body.Period)
	if err := h.Tracker.SetCap(r.Context(), body.CapUSD, period); err != nil {
		writeDBError(w, r, err)
		return
	}
	// Echo the new state.
	h.GetCostCap(w, r)
}

// DeleteCostCap disables enforcement (cap=0). Spent counter is
// preserved so the dashboard still shows the running total; only the
// gate goes off.
func (h *AdminCostCapHandler) DeleteCostCap(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.Tracker == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("not_configured", "cost tracker not wired"))
		return
	}
	if err := h.Tracker.SetCap(r.Context(), 0, h.Tracker.Period()); err != nil {
		writeDBError(w, r, err)
		return
	}
	h.GetCostCap(w, r)
}
