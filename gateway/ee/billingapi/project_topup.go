package billingapi

import (
	"math"
	"net/http"

	"github.com/tidert/tidert/gateway/internal/server/routes"
)

// ProjectTopupHandler sells credit for a published project's balance.
type ProjectTopupHandler struct {
	Projects *routes.ProjectsHandler
	Billing  *BillingHandler
}

// POST /v1/projects/{project_id}/topup — paid by the creator's own Stripe
// customer (invoice in their name), credited to the project's balance.
func (h *ProjectTopupHandler) Topup(w http.ResponseWriter, r *http.Request) {
	p, a, ok := h.Projects.Owned(w, r)
	if !ok {
		return
	}
	if h.Billing == nil || h.Billing.Stripe == nil || !h.Billing.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	var body topupReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.SuccessURL == "" || body.CancelURL == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "success_url, cancel_url required"))
		return
	}
	if err := validateBillingRedirectURL(body.SuccessURL); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_redirect_url", "success_url: "+err.Error()))
		return
	}
	if err := validateBillingRedirectURL(body.CancelURL); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_redirect_url", "cancel_url: "+err.Error()))
		return
	}
	if body.AmountUSD < topupMinUSD || body.AmountUSD > topupMaxUSD {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_amount", "amount_usd out of range"))
		return
	}
	customerID, err := h.Billing.ensureCustomer(r.Context(), p.UserID, p.Email)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	url, err := h.Billing.Stripe.CreateTopupCheckoutSession(customerID, int64(math.Round(body.AmountUSD*100)),
		body.SuccessURL, body.CancelURL, a.ID, p.Email)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url})
}
