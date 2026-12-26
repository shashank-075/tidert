package routes

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/rs/zerolog/log"
	"net/http"

	"github.com/google/uuid"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/background"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/oauthflow"
)

type OAuthHandler struct {
	*AdminHandler
	Store       *oauthflow.Store
	Cipher      *credentials.Cipher
	Credentials *credentials.Repo
}

// RefreshCredential forces an OAuth refresh on the given credential
// regardless of expiry. Used by the dashboard "Refresh token" button
// when an operator wants to push a new access_token immediately (e.g.
// provider rotated keys out-of-band, refresh-token-aging issue).
//
// Provider routing inside background.RefreshCredentialNow:
//   - claude_code     → Anthropic /v1/oauth/token
//   - github_copilot  → GitHub /copilot_internal/v2/token
//   - anything else   → generic OAuth2 refresh_token grant
//
// Returns 200 + the credential's basic shape on success; 4xx/5xx with
// a structured error payload on failure. The error text comes from
// background.RefreshCredentialNow so the operator sees which step
// broke (decrypt, upstream, encrypt, db_write).
func (h *OAuthHandler) RefreshCredential(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.DB == nil || h.Cipher == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("not_configured", "DB or cipher unavailable"))
		return
	}
	credID, err := uuid.Parse(pathParam(r, "cred_id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "cred_id must be UUID"))
		return
	}
	if err := background.RefreshCredentialNow(r.Context(), h.DB, h.Cipher, h.Credentials, credID); err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("refresh_failed", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"cred_id": credID.String(),
	})
}

type copilotStartReq struct {
	Label              string `json:"label"`
	TargetProviderSlug string `json:"target_provider_slug"`
}

func (h *OAuthHandler) StartCopilot(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("not_configured", "OAuth store unavailable"))
		return
	}
	var body copilotStartReq
	_ = decodeJSON(r, &body)
	if body.Label == "" {
		body.Label = "Default"
	}
	if body.TargetProviderSlug == "" {
		body.TargetProviderSlug = "github_copilot"
	}
	flow, err := h.Store.StartCopilot(r.Context(), body.TargetProviderSlug, body.Label)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("upstream_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, flow.Public())
}

type oauth2StartReq struct {
	Label         string `json:"label"`
	ProviderSlug  string `json:"provider_slug"`
	DeviceCodeURL string `json:"device_code_url"`
	TokenEndpoint string `json:"token_endpoint"`
	ClientID      string `json:"client_id"`
	Scope         string `json:"scope"`
}

func (h *OAuthHandler) StartOAuth2(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("not_configured", "OAuth store unavailable"))
		return
	}
	var body oauth2StartReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.Label == "" || body.ProviderSlug == "" || body.DeviceCodeURL == "" || body.TokenEndpoint == "" || body.ClientID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "label + provider_slug + device_code_url + token_endpoint + client_id required"))
		return
	}
	flow, err := h.Store.StartOAuth2(r.Context(), oauthflow.OAuth2StartParams{
		DeviceCodeURL: body.DeviceCodeURL,
		TokenEndpoint: body.TokenEndpoint,
		ClientID:      body.ClientID,
		Scope:         body.Scope,
		ProviderSlug:  body.ProviderSlug,
		Label:         body.Label,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("upstream_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, flow.Public())
}

func (h *OAuthHandler) Status(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	state := pathParam(r, "state")
	if h.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("not_configured", "OAuth store unavailable"))
		return
	}
	flow := h.Store.Get(state)
	if flow == nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "flow_not_found: "+state))
		return
	}
	if flow.Status == "pending" {
		p, _ := auth.FromContext(r.Context())
		assignedBy := ""
		if p != nil {
			assignedBy = p.UserID
		}
		var perr error
		flow, perr = h.Store.Poll(r.Context(), state, func(ctx context.Context, fl *oauthflow.Flow, secret map[string]string) (string, error) {
			return h.persist(ctx, fl, secret, assignedBy)
		})
		if perr != nil {
			log.Error().Err(perr).Str("path", r.URL.Path).Msg("poll_error")
			writeJSON(w, http.StatusInternalServerError, errPayload("poll_error", perr.Error()))
			return
		}
	}
	writeJSON(w, http.StatusOK, flow.Public())
}

func (h *OAuthHandler) Forget(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	state := pathParam(r, "state")
	if h.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("not_configured", "OAuth store unavailable"))
		return
	}
	h.Store.Forget(state)
	writeJSON(w, http.StatusOK, map[string]any{"forgot": true, "state": state})
}

func (h *OAuthHandler) persist(ctx context.Context, flow *oauthflow.Flow, secret map[string]string, assignedBy string) (string, error) {
	if h.DB == nil {
		return "", errors.New("DB not available")
	}
	if h.Cipher == nil {
		return "", errors.New("cipher not available")
	}
	var existing uuid.UUID
	err := h.DB.QueryRow(ctx, `
		SELECT id FROM gateway_credentials
		WHERE provider_slug=$1 AND label=$2
	`, flow.TargetProviderSlug, flow.TargetLabel).Scan(&existing)
	plaintext, _ := json.Marshal(secret)
	encrypted, eerr := h.Cipher.Encrypt(string(plaintext))
	if eerr != nil {
		return "", eerr
	}
	if err == nil {
		_, uerr := h.DB.Exec(ctx, `
			UPDATE gateway_credentials SET encrypted_value=$1, cipher_version=1, status='active' WHERE id=$2
		`, encrypted, existing)
		if uerr != nil {
			return "", uerr
		}
		if h.Credentials != nil {
			h.Credentials.Invalidate("cred:" + existing.String())
		}
		return existing.String(), nil
	}
	newID := uuid.New()
	_, ierr := h.DB.Exec(ctx, `
		INSERT INTO gateway_credentials (id, provider_slug, label, encrypted_value, cipher_version, status, created_at, created_by, live_pool)
		VALUES ($1, $2, $3, $4, 1, 'active', NOW(), $5, true)
	`, newID, flow.TargetProviderSlug, flow.TargetLabel, encrypted, assignedBy)
	if ierr != nil {
		return "", ierr
	}
	return newID.String(), nil
}
