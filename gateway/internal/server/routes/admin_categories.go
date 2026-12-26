package routes

import (
	"encoding/json"
	"github.com/rs/zerolog/log"
	"github.com/tidert/tidert/gateway/internal/account"
	"net/http"
	"regexp"

	"github.com/tidert/tidert/gateway/internal/categories"
)

// AdminCategoriesHandler exposes CRUD on the credential-category
// catalogue and its per-tier failure policy. Mounted under
// /admin/credential-categories.
//
// Every write triggers a Store.Hydrate so the in-memory caches stay
// consistent on THIS instance immediately; peer instances catch up via
// the cluster_sync NOTIFY emitted by the NotifyOnWrite middleware (the
// payload "kind:key" = "category:<slug>" gets routed to the right
// rebuild on each peer).
type AdminCategoriesHandler struct {
	*AdminHandler
	Store *categories.Store
}

var slugRe = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

func (h *AdminCategoriesHandler) List(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.Store == nil {
		writeJSON(w, http.StatusOK, map[string]any{"count": 0, "rows": []any{}})
		return
	}
	all := h.Store.All()
	out := make([]map[string]any, 0, len(all))
	for _, c := range all {
		out = append(out, categoryToMap(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "rows": out})
}

func (h *AdminCategoriesHandler) Get(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	slug := pathParam(r, "slug")
	c := h.Store.Get(slug)
	if c == nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "category_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, categoryToMap(c))
}

type categoryBody struct {
	Slug             string `json:"slug"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	DisplayOrder     *int   `json:"display_order"`
	FailsBeforeBlock *int   `json:"fails_before_block"`
	DefaultCooldownS *int   `json:"default_cooldown_s"`
	MaxAttempts      *int   `json:"max_attempts"`
	AutoRace         *bool  `json:"auto_race"`
	FirstTokenMS     *int   `json:"first_token_timeout_ms"`
	ResponseMS       *int   `json:"response_timeout_ms"`
	RaceAfterMS      *int   `json:"race_after_ms"`
	MaxInflight      *int   `json:"max_inflight"`
	AuthBlockS       *int   `json:"auth_block_s"`
	CreditBlockS     *int   `json:"out_of_credit_block_s"`
}

func (b categoryBody) check() string {
	switch {
	case b.FirstTokenMS != nil && *b.FirstTokenMS != 0 && (*b.FirstTokenMS < 100 || *b.FirstTokenMS > 600000):
		return "first_token_timeout_ms must be 0 (no limit) or between 100 and 600000"
	case b.ResponseMS != nil && (*b.ResponseMS < 1000 || *b.ResponseMS > account.ProviderTimeoutMS()):
		return "response_timeout_ms must be between 1000 and " + itoa(account.ProviderTimeoutMS()) + ", the provider timeout (TIDE_GATEWAY_PROVIDER_TIMEOUT_S)"
	case b.RaceAfterMS != nil && (*b.RaceAfterMS < 0 || *b.RaceAfterMS > 600000):
		return "race_after_ms must be between 0 and 600000"
	case b.MaxInflight != nil && (*b.MaxInflight < 0 || *b.MaxInflight > 100000):
		return "max_inflight must be between 0 (no limit) and 100000"
	case b.AuthBlockS != nil && (*b.AuthBlockS < 1 || *b.AuthBlockS > 604800):
		return "auth_block_s must be between 1 and 604800 (a week)"
	case b.CreditBlockS != nil && (*b.CreditBlockS < 1 || *b.CreditBlockS > 604800):
		return "out_of_credit_block_s must be between 1 and 604800 (a week)"
	}
	return ""
}

func (h *AdminCategoriesHandler) Create(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var body categoryBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badJSON(w, err)
		return
	}
	if !slugRe.MatchString(body.Slug) {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_slug", "slug must match ^[a-z0-9_-]{1,32}$"))
		return
	}
	if body.Name == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "name is required"))
		return
	}
	if msg := body.check(); msg != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_value", msg))
		return
	}
	displayOrder := 100
	if body.DisplayOrder != nil {
		displayOrder = *body.DisplayOrder
	}
	failsBeforeBlock := 3
	if body.FailsBeforeBlock != nil {
		failsBeforeBlock = *body.FailsBeforeBlock
	}
	defaultCooldownS := 30
	if body.DefaultCooldownS != nil {
		defaultCooldownS = *body.DefaultCooldownS
	}
	maxAttempts := 3
	if body.MaxAttempts != nil {
		maxAttempts = *body.MaxAttempts
	}
	autoRace := false
	if body.AutoRace != nil {
		autoRace = *body.AutoRace
	}
	orDefault := func(v *int, d int) int {
		if v != nil {
			return *v
		}
		return d
	}
	if _, err := h.DB.Exec(r.Context(), `
		INSERT INTO gateway_credential_categories
			(slug, name, description, display_order, fails_before_block, default_cooldown_s, max_attempts, auto_race,
			 first_token_timeout_ms, response_timeout_ms, race_after_ms, max_inflight,
			 auth_block_s, out_of_credit_block_s)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
	`, body.Slug, body.Name, body.Description, displayOrder, failsBeforeBlock, defaultCooldownS, maxAttempts, autoRace,
		orDefault(body.FirstTokenMS, categories.DefaultFirstTokenMS), orDefault(body.ResponseMS, categories.DefaultResponseMS),
		orDefault(body.RaceAfterMS, 0), orDefault(body.MaxInflight, 0),
		orDefault(body.AuthBlockS, categories.DefaultAuthBlockS), orDefault(body.CreditBlockS, categories.DefaultCreditBlockS)); err != nil {
		writeDBError(w, r, err)
		return
	}
	if h.Store != nil {
		_ = h.Store.Hydrate(r.Context())
	}
	c := h.Store.Get(body.Slug)
	if c == nil {
		log.Error().Str("slug", body.Slug).Msg("category created but not visible in the cache")
		writeJSON(w, http.StatusInternalServerError, errPayload("inconsistent", "created but not visible in cache"))
		return
	}
	writeJSON(w, http.StatusCreated, categoryToMap(c))
}

func (h *AdminCategoriesHandler) Patch(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	slug := pathParam(r, "slug")
	if h.Store.Get(slug) == nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "category_not_found"))
		return
	}
	var body categoryBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badJSON(w, err)
		return
	}
	if msg := body.check(); msg != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_value", msg))
		return
	}
	// Build a partial UPDATE. Only fields explicitly present in JSON
	// are touched (nil pointer = absent). Always bump updated_at.
	cols := []string{"updated_at = NOW()"}
	args := []any{}
	if body.Name != "" {
		cols = append(cols, "name = $"+itoa(len(args)+1))
		args = append(args, body.Name)
	}
	if body.Description != "" {
		cols = append(cols, "description = $"+itoa(len(args)+1))
		args = append(args, body.Description)
	}
	if body.DisplayOrder != nil {
		cols = append(cols, "display_order = $"+itoa(len(args)+1))
		args = append(args, *body.DisplayOrder)
	}
	if body.FailsBeforeBlock != nil {
		cols = append(cols, "fails_before_block = $"+itoa(len(args)+1))
		args = append(args, *body.FailsBeforeBlock)
	}
	if body.DefaultCooldownS != nil {
		cols = append(cols, "default_cooldown_s = $"+itoa(len(args)+1))
		args = append(args, *body.DefaultCooldownS)
	}
	if body.MaxAttempts != nil {
		cols = append(cols, "max_attempts = $"+itoa(len(args)+1))
		args = append(args, *body.MaxAttempts)
	}
	if body.AutoRace != nil {
		cols = append(cols, "auto_race = $"+itoa(len(args)+1))
		args = append(args, *body.AutoRace)
	}
	for _, f := range []struct {
		col string
		v   *int
	}{{"first_token_timeout_ms", body.FirstTokenMS}, {"response_timeout_ms", body.ResponseMS}, {"race_after_ms", body.RaceAfterMS}, {"max_inflight", body.MaxInflight}, {"auth_block_s", body.AuthBlockS}, {"out_of_credit_block_s", body.CreditBlockS}} {
		if f.v != nil {
			cols = append(cols, f.col+" = $"+itoa(len(args)+1))
			args = append(args, *f.v)
		}
	}
	args = append(args, slug)
	q := "UPDATE gateway_credential_categories SET " + join(cols, ", ") + " WHERE slug = $" + itoa(len(args))
	if _, err := h.DB.Exec(r.Context(), q, args...); err != nil {
		writeDBError(w, r, err)
		return
	}
	if h.Store != nil {
		_ = h.Store.Hydrate(r.Context())
	}
	c := h.Store.Get(slug)
	writeJSON(w, http.StatusOK, categoryToMap(c))
}

// Delete archives a category. Credentials that reference it have their
// category nulled (via the ON DELETE SET NULL FK). Plans that listed
// it keep their allowed_categories array intact (Postgres array can
// contain stale slug; the rebuild simply finds no matching creds for
// it, which is the right behaviour).
func (h *AdminCategoriesHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	slug := pathParam(r, "slug")
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM gateway_credential_categories WHERE slug=$1`, slug)
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "category_not_found"))
		return
	}
	if h.Store != nil {
		_ = h.Store.Hydrate(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "slug": slug})
}

func categoryToMap(c *categories.Category) map[string]any {
	return map[string]any{
		"slug":                   c.Slug,
		"name":                   c.Name,
		"description":            c.Description,
		"display_order":          c.DisplayOrder,
		"fails_before_block":     c.FailsBeforeBlock,
		"default_cooldown_s":     c.DefaultCooldownS,
		"max_attempts":           c.MaxAttempts,
		"auto_race":              c.AutoRace,
		"first_token_timeout_ms": c.FirstTokenMS,
		"response_timeout_ms":    c.ResponseMS,
		"race_after_ms":          c.RaceAfterMS,
		"max_inflight":           c.MaxInflight,
		"auth_block_s":           c.AuthBlockS,
		"out_of_credit_block_s":  c.CreditBlockS,
	}
}

// Local helpers (avoid pulling fmt/strconv just for two calls).
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func join(parts []string, sep string) string {
	if len(parts) == 0 {
		return ""
	}
	n := len(sep) * (len(parts) - 1)
	for _, p := range parts {
		n += len(p)
	}
	buf := make([]byte, 0, n)
	buf = append(buf, parts[0]...)
	for _, p := range parts[1:] {
		buf = append(buf, sep...)
		buf = append(buf, p...)
	}
	return string(buf)
}
