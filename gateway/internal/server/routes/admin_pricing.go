package routes

import (
	"net/http"

	"github.com/tidert/tidert/gateway/internal/pricecatalog"
)

type PricingHandler struct {
	*AdminHandler
	Checker *pricecatalog.Checker
}

func (h *PricingHandler) enabled(w http.ResponseWriter) bool {
	if h.Checker == nil || len(h.Checker.Sources) == 0 {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("price_catalogs_off", "price catalogs are off; set TIDE_GATEWAY_PRICE_CATALOGS=on (or litellm, openrouter, name=format:url) to use them"))
		return false
	}
	return true
}

func (h *PricingHandler) Check(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) || !h.enabled(w) {
		return
	}
	rep, err := h.Checker.Check(r.Context(), r.URL.Query().Get("refresh") == "1")
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (h *PricingHandler) Alerts(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	out := map[string]any{"enabled": h.Checker != nil && len(h.Checker.Sources) > 0, "report": nil, "alerts": []pricecatalog.ModelCheck{}}
	if h.Checker != nil {
		if rep := h.Checker.Last(); rep != nil {
			alerts := []pricecatalog.ModelCheck{}
			for _, m := range rep.Models {
				if m.Status == pricecatalog.StatusMissingPrice || m.Status == pricecatalog.StatusDiffers {
					alerts = append(alerts, m)
				}
			}
			out["report"] = map[string]any{"checked_at": rep.CheckedAt, "counts": rep.Counts, "sources": rep.Sources}
			out["alerts"] = alerts
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *PricingHandler) Import(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) || !h.enabled(w) {
		return
	}
	var body struct {
		Aliases []string `json:"aliases"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if len(body.Aliases) == 0 || len(body.Aliases) > 1000 {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "aliases: 1 to 1000 model aliases"))
		return
	}
	done, skipped, err := h.Checker.Import(r.Context(), body.Aliases)
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	if done == nil {
		done = []pricecatalog.Imported{}
	}
	if skipped == nil {
		skipped = []pricecatalog.Skipped{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"imported": done, "skipped": skipped})
}
