package routes

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/messagenorm"
)

// AdminProviderQuirksHandler exposes CRUD on gateway_provider_quirks
// — the runtime-extensible catalogue of normalisation rules. Operators
// add a quirk via POST; messagenorm.LoadDBQuirks reloads ≤100 ms
// later (notify-driven across all instances).
type AdminProviderQuirksHandler struct {
	*AdminHandler
}

type quirkRowOut struct {
	ID           string         `json:"id"`
	ProviderSlug string         `json:"provider_slug"`
	RuleTemplate string         `json:"rule_template"`
	Params       map[string]any `json:"params"`
	Priority     int            `json:"priority"`
	Enabled      bool           `json:"enabled"`
	Description  string         `json:"description"`
	CreatedAt    string         `json:"created_at"`
	UpdatedAt    string         `json:"updated_at"`
}

// List returns every quirk row, useful for the dashboard's catalogue.
func (h *AdminProviderQuirksHandler) List(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.DB == nil {
		writeJSON(w, http.StatusOK, map[string]any{"count": 0, "rows": []any{}})
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT id::text, provider_slug, rule_template,
		       COALESCE(params, '{}'::jsonb),
		       priority, enabled, COALESCE(description, ''),
		       created_at, updated_at
		FROM gateway_provider_quirks
		ORDER BY provider_slug, priority, created_at
	`)
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	defer rows.Close()
	out := []quirkRowOut{}
	for rows.Next() {
		var q quirkRowOut
		var paramsBytes []byte
		var createdAt, updatedAt interface{ Format(string) string }
		var createdRaw, updatedRaw interface{}
		if err := rows.Scan(&q.ID, &q.ProviderSlug, &q.RuleTemplate, &paramsBytes,
			&q.Priority, &q.Enabled, &q.Description, &createdRaw, &updatedRaw); err != nil {
			continue
		}
		_ = json.Unmarshal(paramsBytes, &q.Params)
		// Best-effort timestamp formatting; we accept the time.Time
		// scanned by pgx (any-typed assertion behind the scenes).
		if t, ok := createdRaw.(interface{ Format(string) string }); ok {
			createdAt = t
		}
		if t, ok := updatedRaw.(interface{ Format(string) string }); ok {
			updatedAt = t
		}
		if createdAt != nil {
			q.CreatedAt = createdAt.Format("2006-01-02T15:04:05Z")
		}
		if updatedAt != nil {
			q.UpdatedAt = updatedAt.Format("2006-01-02T15:04:05Z")
		}
		out = append(out, q)
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "rows": out})
}

type quirkCreateReq struct {
	ProviderSlug string         `json:"provider_slug"`
	RuleTemplate string         `json:"rule_template"`
	Params       map[string]any `json:"params"`
	Priority     *int           `json:"priority"`
	Enabled      *bool          `json:"enabled"`
	Description  string         `json:"description"`
}

// Create inserts a new quirk row and triggers a reload of the
// messagenorm DB-derived chain.
func (h *AdminProviderQuirksHandler) Create(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.DB == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("no_db", "DB unavailable"))
		return
	}
	var body quirkCreateReq
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badJSON(w, err)
		return
	}
	if body.ProviderSlug == "" || body.RuleTemplate == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "provider_slug + rule_template required"))
		return
	}
	paramsJSON := []byte("{}")
	if body.Params != nil {
		if b, err := json.Marshal(body.Params); err == nil {
			paramsJSON = b
		}
	}
	priority := 100
	if body.Priority != nil {
		priority = *body.Priority
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	id := uuid.New()
	if _, err := h.DB.Exec(r.Context(), `
		INSERT INTO gateway_provider_quirks
			(id, provider_slug, rule_template, params, priority, enabled, description)
		VALUES ($1, $2, $3, $4::jsonb, $5, $6, NULLIF($7, ''))
	`, id, body.ProviderSlug, body.RuleTemplate, string(paramsJSON), priority, enabled, body.Description); err != nil {
		writeDBError(w, r, err)
		return
	}
	// Hot reload on this instance immediately; peers catch up via
	// the NOTIFY emitted by NotifyOnWrite middleware.
	_ = messagenorm.LoadDBQuirks(r.Context(), pgxQuerierAdapter{Pool: h.DB})
	writeJSON(w, http.StatusCreated, map[string]any{"id": id.String()})
}

// Delete removes a quirk row by id + reloads.
func (h *AdminProviderQuirksHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id, err := uuid.Parse(pathParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "id must be UUID"))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM gateway_provider_quirks WHERE id=$1`, id)
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "quirk_not_found"))
		return
	}
	_ = messagenorm.LoadDBQuirks(r.Context(), pgxQuerierAdapter{Pool: h.DB})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id.String()})
}

// Patch toggles enabled / updates description / priority. Body shape:
// {"enabled": false} | {"priority": 50} | {"description": "..."}.
func (h *AdminProviderQuirksHandler) Patch(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id, err := uuid.Parse(pathParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "id must be UUID"))
		return
	}
	var body struct {
		Enabled     *bool   `json:"enabled"`
		Priority    *int    `json:"priority"`
		Description *string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badJSON(w, err)
		return
	}
	if body.Enabled != nil {
		_, _ = h.DB.Exec(r.Context(), `UPDATE gateway_provider_quirks SET enabled=$1, updated_at=NOW() WHERE id=$2`, *body.Enabled, id)
	}
	if body.Priority != nil {
		_, _ = h.DB.Exec(r.Context(), `UPDATE gateway_provider_quirks SET priority=$1, updated_at=NOW() WHERE id=$2`, *body.Priority, id)
	}
	if body.Description != nil {
		_, _ = h.DB.Exec(r.Context(), `UPDATE gateway_provider_quirks SET description=$1, updated_at=NOW() WHERE id=$2`, *body.Description, id)
	}
	_ = messagenorm.LoadDBQuirks(r.Context(), pgxQuerierAdapter{Pool: h.DB})
	writeJSON(w, http.StatusOK, map[string]any{"updated": true, "id": id.String()})
}

// pgxQuerierAdapter wraps the gateway's *db.Pool into the minimal
// messagenorm.DBQuerier interface so the loader stays free of pgx
// imports (keeping it a leaf package for clean testing).
type pgxQuerierAdapter struct {
	Pool *db.Pool
}

func (a pgxQuerierAdapter) Query(ctx context.Context, sql string, args ...any) (messagenorm.DBRows, error) {
	rows, err := a.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgxRowsAdapter{Rows: rows}, nil
}

type pgxRowsAdapter struct {
	Rows interface {
		Next() bool
		Scan(...any) error
		Close()
		Err() error
	}
}

func (a pgxRowsAdapter) Next() bool          { return a.Rows.Next() }
func (a pgxRowsAdapter) Scan(d ...any) error { return a.Rows.Scan(d...) }
func (a pgxRowsAdapter) Close()              { a.Rows.Close() }
func (a pgxRowsAdapter) Err() error          { return a.Rows.Err() }

var _ = pgxpool.Pool{} // imported but only for type-clarity; suppress lint
