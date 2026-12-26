package routes

import (
	"encoding/json"
	"fmt"
	"github.com/rs/zerolog/log"
	"net/http"
	"sort"

	"github.com/google/uuid"
	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/credentials"
)

// AdminModelsByCategoryHandler serves the "models grouped by category"
// view + the atomic "create model + wire routes to every credential in
// this category" wizard endpoint. Both are pure conveniences built on
// top of the existing models / routes / credentials tables — there is
// no new storage. A model's membership in a category is DERIVED from
// the routes it has into credentials of that category.
//
// Same alias can show up in multiple categories: a model whose routes
// hit one free credential AND one pro credential lists under both,
// with the picker filtering per-plan at dispatch time.
type AdminModelsByCategoryHandler struct {
	*AdminHandler
	Store       *categories.Store
	Credentials *credentials.Repo
}

type modelInCategory struct {
	Alias            string   `json:"alias"`
	ProviderSlug     string   `json:"provider_slug"`
	RealModelID      string   `json:"real_model_id"`
	CostPerKInput    float64  `json:"cost_per_1k_input_tokens"`
	CostPerKOutput   float64  `json:"cost_per_1k_output_tokens"`
	MaxContextTokens int      `json:"max_context_tokens"`
	RouteCount       int      `json:"route_count"`
	AlsoInCategories []string `json:"also_in_categories"`
}

type categorySection struct {
	Slug         string            `json:"slug"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	DisplayOrder int               `json:"display_order"`
	Models       []modelInCategory `json:"models"`
}

// ListModelsByCategory walks every model, looks at its routes, and
// emits one entry per (model, category) tuple. The dashboard renders
// these as collapsible sections; "uncategorized" collects models
// whose routes land on credentials with NULL category (legacy /
// catch-all credentials).
func (h *AdminModelsByCategoryHandler) ListModelsByCategory(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.DB == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("no_db", "database unavailable"))
		return
	}

	rows, err := h.DB.Query(r.Context(), `
		SELECT
		  m.alias,
		  m.provider_slug,
		  COALESCE(m.real_model_id, ''),
		  COALESCE(m.cost_per_1k_input_tokens, 0)::float8,
		  COALESCE(m.cost_per_1k_output_tokens, 0)::float8,
		  COALESCE(m.max_context_tokens, 0),
		  c.category,
		  COUNT(r.id) as route_count
		FROM gateway_models m
		LEFT JOIN gateway_routes r ON r.model_alias = m.alias
		LEFT JOIN gateway_credentials c ON c.id = r.credential_id AND c.status = 'active'
		WHERE m.archived_at IS NULL
		GROUP BY m.alias, m.provider_slug, m.real_model_id,
		         m.cost_per_1k_input_tokens, m.cost_per_1k_output_tokens,
		         m.max_context_tokens, c.category
		ORDER BY m.alias
	`)
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	defer rows.Close()

	// Aggregate by category. modelsByCat[slug][alias] = entry.
	modelsByCat := make(map[string]map[string]*modelInCategory)
	// aliasInCats[alias] -> set of category slugs (for the
	// "also_in_categories" field, computed in a second pass).
	aliasInCats := make(map[string]map[string]struct{})
	// All model-base info (alias-keyed) so we can fill in uncategorized
	// models that have NO routes at all.
	allModels := make(map[string]*modelInCategory)

	for rows.Next() {
		var alias, providerSlug, realModelID string
		var costIn, costOut float64
		var maxContext int
		var catSlug *string
		var routeCount int
		if err := rows.Scan(&alias, &providerSlug, &realModelID, &costIn, &costOut,
			&maxContext, &catSlug, &routeCount); err != nil {
			continue
		}
		base := &modelInCategory{
			Alias:            alias,
			ProviderSlug:     providerSlug,
			RealModelID:      realModelID,
			CostPerKInput:    costIn,
			CostPerKOutput:   costOut,
			MaxContextTokens: maxContext,
			RouteCount:       routeCount,
		}
		allModels[alias] = base

		// route_count=0 means the LEFT JOIN found no routes; do NOT
		// place under a real category — instead surface in
		// "uncategorized" at the end.
		if routeCount == 0 {
			continue
		}

		key := ""
		if catSlug != nil {
			key = *catSlug
		}
		if _, ok := modelsByCat[key]; !ok {
			modelsByCat[key] = make(map[string]*modelInCategory)
		}
		// Multiple route rows can collapse into the same (alias, cat)
		// entry; sum the route counts.
		if existing, ok := modelsByCat[key][alias]; ok {
			existing.RouteCount += routeCount
		} else {
			cp := *base
			modelsByCat[key][alias] = &cp
		}

		if key != "" {
			if _, ok := aliasInCats[alias]; !ok {
				aliasInCats[alias] = make(map[string]struct{})
			}
			aliasInCats[alias][key] = struct{}{}
		}
	}

	// Second pass: fill in also_in_categories for every (model, cat)
	// entry.
	for catSlug, models := range modelsByCat {
		if catSlug == "" {
			continue // uncategorized
		}
		for alias, m := range models {
			others := []string{}
			for other := range aliasInCats[alias] {
				if other != catSlug {
					others = append(others, other)
				}
			}
			sort.Strings(others)
			m.AlsoInCategories = others
		}
	}

	// Build the response. Categories that exist in the store but have
	// no models still get a section (empty list) so the dashboard can
	// render the "+ Add model" CTA. Categories that have a slug but
	// aren't in the store (e.g. recently deleted) get a synthetic
	// section with their slug as name.
	out := categorySection{}
	_ = out // silence unused
	sections := []categorySection{}
	if h.Store != nil {
		for _, c := range h.Store.All() {
			sec := categorySection{
				Slug:         c.Slug,
				Name:         c.Name,
				Description:  c.Description,
				DisplayOrder: c.DisplayOrder,
				Models:       []modelInCategory{},
			}
			if entries, ok := modelsByCat[c.Slug]; ok {
				for _, m := range entries {
					sec.Models = append(sec.Models, *m)
				}
				sort.Slice(sec.Models, func(i, j int) bool {
					return sec.Models[i].Alias < sec.Models[j].Alias
				})
			}
			sections = append(sections, sec)
		}
	}
	// Any category slug in modelsByCat that wasn't in the store (e.g.
	// stale slug from before a delete): emit a synthetic section so
	// nothing is silently hidden.
	for slug, entries := range modelsByCat {
		if slug == "" {
			continue
		}
		found := false
		for _, s := range sections {
			if s.Slug == slug {
				found = true
				break
			}
		}
		if found {
			continue
		}
		sec := categorySection{
			Slug:         slug,
			Name:         slug + " (orphaned)",
			Description:  "Category slug present on credentials but absent from the catalogue; recreate it via Categories page or re-tag the credentials.",
			DisplayOrder: 9999,
			Models:       []modelInCategory{},
		}
		for _, m := range entries {
			sec.Models = append(sec.Models, *m)
		}
		sort.Slice(sec.Models, func(i, j int) bool {
			return sec.Models[i].Alias < sec.Models[j].Alias
		})
		sections = append(sections, sec)
	}
	sort.Slice(sections, func(i, j int) bool {
		if sections[i].DisplayOrder != sections[j].DisplayOrder {
			return sections[i].DisplayOrder < sections[j].DisplayOrder
		}
		return sections[i].Slug < sections[j].Slug
	})

	// Uncategorized = models with routes to credentials having NULL
	// category + models with no routes at all.
	uncat := []modelInCategory{}
	if entries, ok := modelsByCat[""]; ok {
		for _, m := range entries {
			uncat = append(uncat, *m)
		}
	}
	for alias, base := range allModels {
		if base.RouteCount > 0 {
			continue // already placed in a category section or in uncat above
		}
		// Make sure we don't double-add aliases that may have appeared
		// under a category with route_count > 0 already.
		alreadyIn := false
		for _, e := range uncat {
			if e.Alias == alias {
				alreadyIn = true
				break
			}
		}
		if alreadyIn {
			continue
		}
		uncat = append(uncat, *base)
	}
	sort.Slice(uncat, func(i, j int) bool {
		return uncat[i].Alias < uncat[j].Alias
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"categories":    sections,
		"uncategorized": uncat,
	})
}

type wireCategoryRequest struct {
	Category                 string  `json:"category"`
	ProviderSlug             string  `json:"provider_slug"`
	Alias                    string  `json:"alias"`
	RealModelID              string  `json:"real_model_id"`
	CostPerKInputTokens      float64 `json:"cost_per_1k_input_tokens"`
	CostPerKOutputTokens     float64 `json:"cost_per_1k_output_tokens"`
	CostPerKCacheReadTokens  float64 `json:"cost_per_1k_cache_read_tokens"`
	CostPerKCacheWriteTokens float64 `json:"cost_per_1k_cache_write_tokens"`
	MaxContextTokens         int     `json:"max_context_tokens"`
	TokenMultiplier          float64 `json:"token_multiplier"`
	// DryRun: when true, just compute + return what would be created
	// without writing anything. Used by the wizard preview step.
	DryRun bool `json:"dry_run"`
}

type wireCategoryResponse struct {
	DryRun        bool            `json:"dry_run"`
	Category      string          `json:"category"`
	ModelCreated  bool            `json:"model_created"`
	ModelExisted  bool            `json:"model_existed"`
	RoutesCreated int             `json:"routes_created"`
	RoutesExisted int             `json:"routes_existed"`
	Plan          []wirePlanEntry `json:"plan"`
}

type wirePlanEntry struct {
	CredentialID    string `json:"credential_id"`
	CredentialLabel string `json:"credential_label"`
	Priority        int    `json:"priority"`
	WillCreate      bool   `json:"will_create"`
}

// WireModelToCategory does in one atomic flow:
//  1. INSERT INTO gateway_models  ... ON CONFLICT (alias) DO NOTHING
//     so a re-add of the same alias under a different category is a
//     no-op on the model row.
//  2. SELECT all active credentials in (provider_slug, category).
//  3. For each cred, INSERT INTO gateway_routes  ... ON CONFLICT
//     DO NOTHING. Priority is the highest existing priority for the
//     alias + 1 (so re-runs always tack new credentials on at the end
//     rather than re-numbering and disturbing established traffic).
//
// DryRun mode skips every write and just returns the plan, used by
// the wizard's preview step.
func (h *AdminModelsByCategoryHandler) WireModelToCategory(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.DB == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("no_db", "database unavailable"))
		return
	}
	var body wireCategoryRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		badJSON(w, err)
		return
	}
	if body.Category == "" || body.ProviderSlug == "" || body.Alias == "" || body.RealModelID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "category + provider_slug + alias + real_model_id required"))
		return
	}

	ctx := r.Context()

	// 1. Find the highest existing priority for this alias so we can
	// extend (not re-number) on a re-wire of the same alias.
	var maxPriority *int
	_ = h.DB.QueryRow(ctx, `
		SELECT MAX(priority) FROM gateway_routes WHERE model_alias = $1
	`, body.Alias).Scan(&maxPriority)
	nextPriority := 0
	if maxPriority != nil {
		nextPriority = *maxPriority + 1
	}

	// 2. List credentials in (provider, category) we'll wire to.
	credRows, err := h.DB.Query(ctx, `
		SELECT id, label
		FROM gateway_credentials
		WHERE provider_slug = $1 AND category = $2 AND status = 'active'
		ORDER BY created_at DESC
	`, body.ProviderSlug, body.Category)
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	type credEntry struct {
		ID    uuid.UUID
		Label string
	}
	var creds []credEntry
	for credRows.Next() {
		var ce credEntry
		if err := credRows.Scan(&ce.ID, &ce.Label); err == nil {
			creds = append(creds, ce)
		}
	}
	credRows.Close()
	if len(creds) == 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("no_creds",
			fmt.Sprintf("no active credential found for provider=%s category=%s — create one first", body.ProviderSlug, body.Category)))
		return
	}

	// 3. Detect which routes already exist (idempotent re-runs).
	existingRoutes := make(map[string]struct{})
	exRows, err := h.DB.Query(ctx, `
		SELECT credential_id FROM gateway_routes WHERE model_alias = $1
	`, body.Alias)
	if err == nil {
		for exRows.Next() {
			var cid uuid.UUID
			if err := exRows.Scan(&cid); err == nil {
				existingRoutes[cid.String()] = struct{}{}
			}
		}
		exRows.Close()
	}

	// 4. Build the wiring plan.
	plan := []wirePlanEntry{}
	p := nextPriority
	for _, ce := range creds {
		_, already := existingRoutes[ce.ID.String()]
		entry := wirePlanEntry{
			CredentialID:    ce.ID.String(),
			CredentialLabel: ce.Label,
			WillCreate:      !already,
		}
		if !already {
			entry.Priority = p
			p++
		} else {
			entry.Priority = -1
		}
		plan = append(plan, entry)
	}

	resp := wireCategoryResponse{
		DryRun:   body.DryRun,
		Category: body.Category,
		Plan:     plan,
	}

	// 5. Check whether the model already exists. Needed for both
	// dry-run and live to report ModelCreated/ModelExisted accurately.
	var modelExists bool
	_ = h.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_models WHERE alias = $1 AND archived_at IS NULL)`, body.Alias).Scan(&modelExists)
	resp.ModelExisted = modelExists

	if body.DryRun {
		writeJSON(w, http.StatusOK, resp)
		return
	}

	// 6. Live mode: do the writes inside a transaction so partial
	// failures don't leave half-wired models behind.
	tx, err := h.DB.Begin(ctx)
	if err != nil {
		writeDBError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)

	if !modelExists {
		_, err = tx.Exec(ctx, `
			INSERT INTO gateway_models
				(alias, provider_slug, real_model_id,
				 cost_per_1k_input_tokens, cost_per_1k_output_tokens,
				 cost_per_1k_cache_read_tokens, cost_per_1k_cache_write_tokens,
				 token_multiplier, max_context_tokens,
				 is_custom, metadata, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7,
			        COALESCE(NULLIF($8::float8, 0), 1.0),
			        NULLIF($9::int, 0),
			        false, '{}'::jsonb, NOW(), NOW())
			ON CONFLICT (alias) DO NOTHING
		`, body.Alias, body.ProviderSlug, body.RealModelID,
			body.CostPerKInputTokens, body.CostPerKOutputTokens,
			body.CostPerKCacheReadTokens, body.CostPerKCacheWriteTokens,
			body.TokenMultiplier, body.MaxContextTokens)
		if err != nil {
			log.Error().Err(err).Str("path", r.URL.Path).Msg("request failed")
			writeJSON(w, http.StatusInternalServerError, errPayload("db_model_insert", err.Error()))
			return
		}
		resp.ModelCreated = true
	}

	for _, e := range plan {
		if !e.WillCreate {
			resp.RoutesExisted++
			continue
		}
		credUUID, perr := uuid.Parse(e.CredentialID)
		if perr != nil {
			continue
		}
		id := uuid.New()
		_, err := tx.Exec(ctx, `
			INSERT INTO gateway_routes
				(id, model_alias, credential_id, priority, provider_slug,
				 real_model_id, dispatch_headers, updated_at)
			VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), '{}'::jsonb, NOW())
			ON CONFLICT DO NOTHING
		`, id, body.Alias, credUUID, e.Priority, body.ProviderSlug, body.RealModelID)
		if err != nil {
			log.Error().Err(err).Str("path", r.URL.Path).Msg("request failed")
			writeJSON(w, http.StatusInternalServerError, errPayload("db_route_insert", err.Error()))
			return
		}
		resp.RoutesCreated++
	}

	if err := tx.Commit(ctx); err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("request failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("db_commit", err.Error()))
		return
	}

	// Bust caches so the next chat call sees the new routes
	// immediately without waiting for the 60s config refresher.
	if h.Credentials != nil {
		h.Credentials.InvalidateRoutes(body.Alias)
		h.Credentials.InvalidateAll()
	}
	if h.Store != nil {
		_ = h.Store.RebuildAllPlanAllowed(ctx)
	}

	writeJSON(w, http.StatusCreated, resp)
}
