package routes

import (
	"context"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/quota"
)

// ProjectsHandler lets a creator run the prepaid account of a published
// project: open it, mint the key the runtime bills its end users with, top it
// up, and read its spend per end user. Only the creator's own session may do
// this — never an API key, a project key or an embed visitor.
type ProjectsHandler struct {
	DB             *db.Pool
	Billing        *BillingHandler
	APIKeyVerifier *auth.APIKeyVerifier
	KeysEnabled    bool // a key is useless when the gateway does not accept API keys
	Quota          *quota.Engine
}

const maxKeysPerProject = 5

// Project keys can only call models; they cannot manage keys or billing.
var projectKeyScopes = []string{"chat:write", "models:read", "count_tokens:write"}

var projectIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

func (h *ProjectsHandler) creator(w http.ResponseWriter, r *http.Request) (*auth.Principal, bool) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil || p.UserID == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return nil, false
	}
	if p.TokenType == "api_key" || p.EmbedUser != "" || db.IsProjectAccount(p.UserID) {
		writeJSON(w, http.StatusForbidden, errPayload("forbidden", "creator session required"))
		return nil, false
	}
	return p, true
}

func accountIDParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	pid := pathParam(r, "project_id")
	if !projectIDRe.MatchString(pid) {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "invalid project id"))
		return "", false
	}
	return db.ProjectAccountPrefix + pid, true
}

// owned loads the account and checks the caller created it. A missing account
// and someone else's account answer the same 404.
func (h *ProjectsHandler) owned(w http.ResponseWriter, r *http.Request) (*auth.Principal, *db.ProjectAccount, bool) {
	p, ok := h.creator(w, r)
	if !ok {
		return nil, nil, false
	}
	id, ok := accountIDParam(w, r)
	if !ok {
		return nil, nil, false
	}
	a, err := h.DB.GetProjectAccount(r.Context(), id)
	if errors.Is(err, db.ErrNoProjectAccount) || (err == nil && a.OwnerUserID != p.UserID) {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "project account not found"))
		return nil, nil, false
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "lookup failed"))
		return nil, nil, false
	}
	return p, a, true
}

func accountView(a *db.ProjectAccount) map[string]any {
	return map[string]any{
		"id": a.ID, "name": a.Name, "mode": a.Mode,
		"balance_usd": a.BalanceUSD, "granted_total_usd": a.GrantedUSD,
	}
}

func (h *ProjectsHandler) mirror(a *db.ProjectAccount) {
	if h.Quota != nil && a != nil {
		h.Quota.SetProject(a.ID, a.OwnerUserID, a.Mode)
		h.Quota.SetOverageBalance(a.ID, a.BalanceUSD) // the DB balance is authoritative here
	}
}

// PUT /v1/projects/{project_id}/mode {"mode":"test"|"live"} — going live
// needs a funded balance: from then on end users are billed on it.
func (h *ProjectsHandler) SetMode(w http.ResponseWriter, r *http.Request) {
	_, a, ok := h.owned(w, r)
	if !ok {
		return
	}
	var body struct {
		Mode string `json:"mode"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.Mode != db.ProjectModeTest && body.Mode != db.ProjectModeLive {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_mode", "mode must be test or live"))
		return
	}
	if body.Mode == db.ProjectModeLive && a.BalanceUSD <= 0 {
		writeJSON(w, http.StatusConflict, errPayload("balance_required", "top up the project before going live"))
		return
	}
	a, err := h.DB.SetProjectMode(r.Context(), a.ID, body.Mode)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "update failed"))
		return
	}
	h.mirror(a)
	writeJSON(w, http.StatusOK, accountView(a))
}

// PUT /v1/projects/{project_id}/account — idempotent open.
func (h *ProjectsHandler) EnsureAccount(w http.ResponseWriter, r *http.Request) {
	p, ok := h.creator(w, r)
	if !ok {
		return
	}
	id, ok := accountIDParam(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	_ = decodeJSON(r, &body)
	name := strings.TrimSpace(body.Name)
	if len(name) > 120 {
		name = name[:120]
	}
	if a, err := h.DB.GetProjectAccount(r.Context(), id); err == nil && a.OwnerUserID != p.UserID {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "project account not found"))
		return
	}
	a, err := h.DB.EnsureProjectAccount(r.Context(), id, p.UserID, name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "create failed"))
		return
	}
	if a.OwnerUserID != p.UserID { // lost a concurrent race for the same id
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "project account not found"))
		return
	}
	h.mirror(a)
	writeJSON(w, http.StatusOK, accountView(a))
}

// GET /v1/projects/{project_id}/account
func (h *ProjectsHandler) GetAccount(w http.ResponseWriter, r *http.Request) {
	if _, a, ok := h.owned(w, r); ok {
		writeJSON(w, http.StatusOK, accountView(a))
	}
}

// POST /v1/projects/{project_id}/keys — the secret is returned once.
func (h *ProjectsHandler) CreateKey(w http.ResponseWriter, r *http.Request) {
	_, a, ok := h.owned(w, r)
	if !ok {
		return
	}
	if !h.KeysEnabled {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("keys_disabled", "API keys are not enabled on this gateway"))
		return
	}
	var active int
	if err := h.DB.QueryRow(r.Context(),
		`SELECT count(*) FROM gateway_api_keys WHERE user_id = $1 AND revoked_at IS NULL`, a.ID).Scan(&active); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "quota check failed"))
		return
	}
	if active >= maxKeysPerProject {
		writeJSON(w, http.StatusTooManyRequests, errPayload("too_many_keys", "revoke an existing project key first"))
		return
	}
	token, prefix, hash, err := auth.GenerateAPIKey()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "rng failed"))
		return
	}
	var keyID string
	var createdAt time.Time
	if err := h.DB.QueryRow(r.Context(), `
		INSERT INTO gateway_api_keys (user_id, prefix, hash, name, scopes, expires_at)
		VALUES ($1, $2, $3, 'project', $4::text[], NULL)
		RETURNING id::text, created_at
	`, a.ID, prefix, hash, projectKeyScopes).Scan(&keyID, &createdAt); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "insert failed"))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": keyID, "token": token, "prefix": prefix, "scopes": projectKeyScopes, "created_at": createdAt,
	})
}

// DELETE /v1/projects/{project_id}/keys/{key_id}
func (h *ProjectsHandler) RevokeKey(w http.ResponseWriter, r *http.Request) {
	_, a, ok := h.owned(w, r)
	if !ok {
		return
	}
	keyID := strings.TrimSpace(pathParam(r, "key_id"))
	tag, err := h.DB.Exec(r.Context(), `
		UPDATE gateway_api_keys SET revoked_at = NOW()
		WHERE id::text = $1 AND user_id = $2 AND revoked_at IS NULL
	`, keyID, a.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "update failed"))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "key not found"))
		return
	}
	if h.APIKeyVerifier != nil {
		h.APIKeyVerifier.Invalidate(keyID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /v1/projects/{project_id}/topup — paid by the creator's own Stripe
// customer (invoice in their name), credited to the project's balance.
func (h *ProjectsHandler) Topup(w http.ResponseWriter, r *http.Request) {
	p, a, ok := h.owned(w, r)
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

type endUserSpend struct {
	EndUser      string  `json:"end_user"`
	Requests     int64   `json:"requests"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"cost_usd"`
	LastAt       *string `json:"last_at"`
}

// GET /v1/projects/{project_id}/usage?days=30 — spend in total and per end
// user (requests without an end user are grouped under "").
func (h *ProjectsHandler) Usage(w http.ResponseWriter, r *http.Request) {
	_, a, ok := h.owned(w, r)
	if !ok {
		return
	}
	days := 30
	if v, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && v > 0 && v <= 365 {
		days = v
	}
	rows, err := projectSpend(r.Context(), h.DB, a.ID, days)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "query failed"))
		return
	}
	var total endUserSpend
	for _, s := range rows {
		total.Requests += s.Requests
		total.InputTokens += s.InputTokens
		total.OutputTokens += s.OutputTokens
		total.CostUSD += s.CostUSD
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days": days, "mode": a.Mode, "balance_usd": a.BalanceUSD, "total": total, "end_users": rows,
	})
}

func projectSpend(ctx context.Context, pool *db.Pool, accountID string, days int) ([]endUserSpend, error) {
	rows, err := pool.Query(ctx, `
		SELECT COALESCE(end_user, ''), COUNT(*),
		       COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0),
		       COALESCE(SUM(total_cost_usd), 0)::float8,
		       to_char(MAX(created_at) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
		FROM gateway_usage_events
		WHERE project_account = $1 AND created_at >= NOW() - make_interval(days => $2)
		GROUP BY 1
		ORDER BY 5 DESC
		LIMIT 1000
	`, accountID, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]endUserSpend, 0, 16)
	for rows.Next() {
		var s endUserSpend
		if err := rows.Scan(&s.EndUser, &s.Requests, &s.InputTokens, &s.OutputTokens, &s.CostUSD, &s.LastAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
