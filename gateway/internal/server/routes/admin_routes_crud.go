package routes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tidert/tidert/gateway/internal/safeurl"
)

func (h *AdminWritesHandler) checkCredentialEndpointOrigin(r *http.Request, credID uuid.UUID, routeBaseURL string) error {
	trimmed := strings.TrimSpace(routeBaseURL)
	if trimmed == "" {
		return nil
	}
	if err := safeurl.ValidateEndpoint(trimmed, false); err != nil {
		return err
	}
	var credProvider string
	var provBase, provCompat *string
	if err := h.DB.QueryRow(r.Context(), `
		SELECT c.provider_slug, p.base_url, p.compat
		FROM gateway_credentials c
		JOIN gateway_providers p ON p.slug = c.provider_slug
		WHERE c.id = $1
	`, credID).Scan(&credProvider, &provBase, &provCompat); err != nil {
		return nil
	}
	expected := ptrStrOr(provBase, "")
	if expected == "" {
		expected = canonicalProviderBase(credProvider, ptrStrOr(provCompat, ""))
	}
	if expected != "" && !safeurl.SameEndpointOrigin(expected, trimmed) {
		return fmt.Errorf("route base_url origin does not match credential provider %q origin", credProvider)
	}
	return nil
}

type routeCreate struct {
	ModelAlias      string            `json:"model_alias"`
	CredentialID    string            `json:"credential_id"`
	Priority        int               `json:"priority"`
	ProviderSlug    string            `json:"provider_slug"`
	RealModelID     string            `json:"real_model_id"`
	Compat          string            `json:"compat"`
	BaseURL         string            `json:"base_url"`
	DispatchHeaders map[string]string `json:"dispatch_headers"`
}

func (h *AdminWritesHandler) ListRoutes(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT gr.id, gr.model_alias, gr.credential_id, gr.priority,
		       gr.provider_slug, gr.real_model_id, gr.compat, gr.base_url,
		       COALESCE(gr.dispatch_headers, '{}'::jsonb), gr.updated_at,
		       gc.label, gc.provider_slug
		FROM gateway_routes gr
		LEFT JOIN gateway_credentials gc ON gc.id = gr.credential_id
		ORDER BY gr.model_alias, gr.priority
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var rid, cid uuid.UUID
		var modelAlias string
		var priority int
		var ps, rm, cmp, bu, credLabel, credProvider *string
		var dh json.RawMessage
		var updatedAt time.Time
		if err := rows.Scan(&rid, &modelAlias, &cid, &priority, &ps, &rm, &cmp, &bu, &dh, &updatedAt, &credLabel, &credProvider); err != nil {
			continue
		}
		// Pull live block state from the in-memory health store. The
		// store is keyed by credential_id (block is at credential level,
		// affects every route bound to it); rows fall back to zero
		// values when the gateway just started or the credential has
		// never dispatched.
		isBlocked := false
		consecFails := 0
		lastErr := ""
		if h.Health != nil {
			if hs := h.Health.Lookup(cid.String()); hs != nil {
				isBlocked = hs.Blocked && (hs.BlockedUntil.IsZero() || time.Now().Before(hs.BlockedUntil))
				consecFails = hs.ConsecutiveFails
				lastErr = hs.LastError
			}
		}
		out = append(out, map[string]any{
			"id":                       rid.String(),
			"model_alias":              modelAlias,
			"credential_id":            cid.String(),
			"priority":                 priority,
			"provider_slug":            ptrStrOr(ps, ""),
			"real_model_id":            ptrStrOr(rm, ""),
			"compat":                   ptrStrOr(cmp, ""),
			"base_url":                 ptrStr(bu),
			"dispatch_headers":         jsonRaw(dh),
			"updated_at":               updatedAt.Format(time.RFC3339),
			"credential_label":         ptrStr(credLabel),
			"credential_provider_slug": ptrStr(credProvider),
			"is_blocked":               isBlocked,
			"consecutive_failures":     consecFails,
			"last_error":               lastErr,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "rows": out})
}

// UnblockRoute clears the in-memory health block for the credential
// bound to the given route. Used by the dashboard's "Unblock now"
// button so an operator can force a credential back online ahead of
// the cooldown (typical case: provider had a transient outage that
// has visibly recovered but the 30 s cooldown is still ticking).
// Block state lives at credential level, so unblocking one route
// effectively unblocks every route that shares the same credential.
func (h *AdminWritesHandler) UnblockRoute(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rid := pathParam(r, "route_id")
	id, err := uuid.Parse(rid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "route_id must be UUID"))
		return
	}
	var credID uuid.UUID
	if err := h.DB.QueryRow(r.Context(),
		`SELECT credential_id FROM gateway_routes WHERE id=$1`, id,
	).Scan(&credID); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "route_not_found"))
		return
	}
	if h.Health == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("no_health_store", "route_health store not wired"))
		return
	}
	h.Health.Reset(credID.String())
	writeRouteByID(w, r, h.AdminHandler, id.String(), http.StatusOK)
}

func (h *AdminWritesHandler) CreateRoute(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var body routeCreate
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.ModelAlias == "" || body.CredentialID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model_alias + credential_id required"))
		return
	}
	credID, err := uuid.Parse(body.CredentialID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential_id must be UUID"))
		return
	}
	if err := h.checkCredentialEndpointOrigin(r, credID, body.BaseURL); err != nil {
		status := http.StatusBadRequest
		code := "invalid_endpoint"
		if strings.Contains(err.Error(), "does not match") {
			status = http.StatusConflict
			code = "credential_host_mismatch"
		}
		writeJSON(w, status, errPayload(code, err.Error()))
		return
	}
	dispatchJSON := []byte("{}")
	if len(body.DispatchHeaders) > 0 {
		if b, err := json.Marshal(body.DispatchHeaders); err == nil {
			dispatchJSON = b
		}
	}
	// Default provider_slug / compat from the credential's provider when
	// the client didn't supply them. Without this, gateway_routes' NOT
	// NULL constraints on those columns fire a 500 and the dashboard
	// route-create dialog is broken.
	providerSlug := body.ProviderSlug
	compat := body.Compat
	if providerSlug == "" || compat == "" {
		var credProvider string
		var providerCompat *string
		if err := h.DB.QueryRow(r.Context(), `
			SELECT c.provider_slug, p.compat
			FROM gateway_credentials c
			JOIN gateway_providers   p ON p.slug = c.provider_slug
			WHERE c.id = $1
		`, credID).Scan(&credProvider, &providerCompat); err == nil {
			if providerSlug == "" {
				providerSlug = credProvider
			}
			if compat == "" && providerCompat != nil {
				compat = *providerCompat
			}
		}
	}
	id := uuid.New()
	_, err = h.DB.Exec(r.Context(), `
		INSERT INTO gateway_routes (id, model_alias, credential_id, priority, provider_slug, real_model_id, compat, base_url, dispatch_headers, updated_at)
		VALUES ($1, $2, $3, $4, NULLIF($5,''), NULLIF($6,''), NULLIF($7,''), NULLIF($8,''), $9::jsonb, NOW())
	`, id, body.ModelAlias, credID, body.Priority, providerSlug, body.RealModelID, compat, body.BaseURL, string(dispatchJSON))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	writeRouteByID(w, r, h.AdminHandler, id.String(), http.StatusCreated)
}

func writeRouteByID(w http.ResponseWriter, r *http.Request, h *AdminHandler, routeID string, status int) {
	id, err := uuid.Parse(routeID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "route_id must be UUID"))
		return
	}
	var modelAlias string
	var credID uuid.UUID
	var priority int
	var providerSlug, realModelID, compat, baseURL *string
	var dispatchHeaders json.RawMessage
	var updatedAt time.Time
	if err := h.DB.QueryRow(r.Context(), `
		SELECT model_alias, credential_id, priority, provider_slug, real_model_id, compat, base_url,
		       COALESCE(dispatch_headers, '{}'::jsonb), updated_at
		FROM gateway_routes WHERE id=$1
	`, id).Scan(&modelAlias, &credID, &priority, &providerSlug, &realModelID, &compat, &baseURL, &dispatchHeaders, &updatedAt); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "route_not_found"))
		return
	}
	var credLabel, credProvider *string
	_ = h.DB.QueryRow(r.Context(), `SELECT label, provider_slug FROM gateway_credentials WHERE id=$1`, credID).Scan(&credLabel, &credProvider)
	// Live block state — same source as ListRoutes so the two stay
	// consistent (and the "Unblock now" button's response shows the
	// cleared state without a subsequent refresh).
	isBlocked := false
	consecFails := 0
	lastErr := ""
	if h.Health != nil {
		if hs := h.Health.Lookup(credID.String()); hs != nil {
			isBlocked = hs.Blocked && (hs.BlockedUntil.IsZero() || time.Now().Before(hs.BlockedUntil))
			consecFails = hs.ConsecutiveFails
			lastErr = hs.LastError
		}
	}
	writeJSON(w, status, map[string]any{
		"id":                       id.String(),
		"model_alias":              modelAlias,
		"credential_id":            credID.String(),
		"priority":                 priority,
		"updated_at":               updatedAt.Format(time.RFC3339),
		"provider_slug":            ptrStrOr(providerSlug, ""),
		"real_model_id":            ptrStrOr(realModelID, ""),
		"compat":                   ptrStrOr(compat, ""),
		"base_url":                 ptrStr(baseURL),
		"dispatch_headers":         jsonRaw(dispatchHeaders),
		"credential_label":         ptrStr(credLabel),
		"credential_provider_slug": ptrStr(credProvider),
		"is_blocked":               isBlocked,
		"consecutive_failures":     consecFails,
		"last_error":               lastErr,
	})
}

func (h *AdminWritesHandler) PatchRoute(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rid := pathParam(r, "route_id")
	id, err := uuid.Parse(rid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "route_id must be UUID"))
		return
	}
	var body map[string]any
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	allowed := map[string]bool{
		"priority": true, "provider_slug": true, "real_model_id": true,
		"compat": true, "base_url": true, "credential_id": true,
	}
	if dh, ok := body["dispatch_headers"]; ok {
		b, _ := json.Marshal(dh)
		_, _ = h.DB.Exec(r.Context(), `UPDATE gateway_routes SET dispatch_headers=$1::jsonb, updated_at=NOW() WHERE id=$2`, string(b), id)
		delete(body, "dispatch_headers")
	}
	if len(body) > 0 {
		var curCredID uuid.UUID
		var curBase *string
		if err := h.DB.QueryRow(r.Context(), `SELECT credential_id, base_url FROM gateway_routes WHERE id=$1`, id).Scan(&curCredID, &curBase); err != nil {
			writeJSON(w, http.StatusNotFound, errPayload("not_found", "route_not_found"))
			return
		}
		targetCredID := curCredID
		if rawCred, hasCred := body["credential_id"]; hasCred {
			s, ok := rawCred.(string)
			if !ok {
				writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential_id must be UUID"))
				return
			}
			u, perr := uuid.Parse(s)
			if perr != nil {
				writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential_id must be UUID"))
				return
			}
			targetCredID = u
		}
		targetBase := ptrStrOr(curBase, "")
		if rawBase, hasBase := body["base_url"]; hasBase {
			if rawBase == nil {
				targetBase = ""
			} else if s, ok := rawBase.(string); ok {
				targetBase = s
			} else {
				writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", "base_url must be a string"))
				return
			}
		}
		if err := h.checkCredentialEndpointOrigin(r, targetCredID, targetBase); err != nil {
			status := http.StatusBadRequest
			code := "invalid_endpoint"
			if strings.Contains(err.Error(), "does not match") {
				status = http.StatusConflict
				code = "credential_host_mismatch"
			}
			writeJSON(w, status, errPayload(code, err.Error()))
			return
		}
		parts := []string{}
		args := []any{}
		i := 1
		for k, v := range body {
			if !allowed[k] {
				writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", fmt.Sprintf("field %q not updatable", k)))
				return
			}
			if k == "credential_id" {
				if s, ok := v.(string); ok {
					if u, err := uuid.Parse(s); err == nil {
						parts = append(parts, fmt.Sprintf("credential_id=$%d", i))
						args = append(args, u)
						i++
						continue
					}
				}
				writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential_id must be UUID"))
				return
			}
			parts = append(parts, fmt.Sprintf("%s=$%d", k, i))
			args = append(args, v)
			i++
		}
		args = append(args, id)
		sql := fmt.Sprintf("UPDATE gateway_routes SET %s, updated_at=NOW() WHERE id=$%d", strings.Join(parts, ", "), i)
		if _, err := h.DB.Exec(r.Context(), sql, args...); err != nil {
			writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
			return
		}
	}
	writeRouteByID(w, r, h.AdminHandler, id.String(), http.StatusOK)
}

func (h *AdminWritesHandler) DeleteRoute(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rid := pathParam(r, "route_id")
	id, err := uuid.Parse(rid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "route_id must be UUID"))
		return
	}
	var alias string
	if rerr := h.DB.QueryRow(r.Context(), `SELECT model_alias FROM gateway_routes WHERE id=$1`, id).Scan(&alias); rerr != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "route_not_found"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM gateway_routes WHERE id=$1`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "route_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id.String(), "model_alias": alias})
}

func (h *AdminWritesHandler) PromoteRoute(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rid := pathParam(r, "route_id")
	id, err := uuid.Parse(rid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "route_id must be UUID"))
		return
	}
	var alias string
	if err := h.DB.QueryRow(r.Context(), `SELECT model_alias FROM gateway_routes WHERE id=$1`, id).Scan(&alias); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "route not found"))
		return
	}
	_, err = h.DB.Exec(r.Context(), `
		WITH ranked AS (
			SELECT id, ROW_NUMBER() OVER (ORDER BY CASE WHEN id=$1 THEN 0 ELSE 1 END, priority) AS rn
			FROM gateway_routes
			WHERE model_alias=$2
		)
		UPDATE gateway_routes gr SET priority = ranked.rn - 1, updated_at = NOW()
		FROM ranked WHERE gr.id = ranked.id
	`, id, alias)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	writeRouteByID(w, r, h.AdminHandler, id.String(), http.StatusOK)
}

func (h *AdminWritesHandler) PutRouteByAlias(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	alias := pathParam(r, "alias")
	var body routeCreate
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	credID, err := uuid.Parse(body.CredentialID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential_id must be UUID"))
		return
	}
	if err := h.checkCredentialEndpointOrigin(r, credID, body.BaseURL); err != nil {
		status := http.StatusBadRequest
		code := "invalid_endpoint"
		if strings.Contains(err.Error(), "does not match") {
			status = http.StatusConflict
			code = "credential_host_mismatch"
		}
		writeJSON(w, status, errPayload(code, err.Error()))
		return
	}
	dispatchJSON := []byte("{}")
	if len(body.DispatchHeaders) > 0 {
		if b, err := json.Marshal(body.DispatchHeaders); err == nil {
			dispatchJSON = b
		}
	}
	tx, err := h.DB.Begin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(), `DELETE FROM gateway_routes WHERE model_alias=$1`, alias); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	id := uuid.New()
	if _, err := tx.Exec(r.Context(), `
		INSERT INTO gateway_routes (id, model_alias, credential_id, priority, provider_slug, real_model_id, compat, base_url, dispatch_headers, updated_at)
		VALUES ($1, $2, $3, 0, NULLIF($4,''), NULLIF($5,''), NULLIF($6,''), NULLIF($7,''), $8::jsonb, NOW())
	`, id, alias, credID, body.ProviderSlug, body.RealModelID, body.Compat, body.BaseURL, string(dispatchJSON)); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	writeRouteByID(w, r, h.AdminHandler, id.String(), http.StatusOK)
}
