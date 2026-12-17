package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

func resolveEntryAgent(def *schema.AppDefinition, sessionEntry string) (string, *schema.Brain) {
	if def == nil || len(def.Agents) == 0 {
		return "", nil
	}
	pick := func(id string) (string, *schema.Brain) {
		for i := range def.Agents {
			if def.Agents[i].ID == id {
				return def.Agents[i].ID, &def.Agents[i].Brain
			}
		}
		return "", nil
	}
	if sessionEntry != "" {
		if id, b := pick(sessionEntry); b != nil {
			return id, b
		}
	}
	if def.Runtime != nil && def.Runtime.EntryAgent != "" {
		if id, b := pick(def.Runtime.EntryAgent); b != nil {
			return id, b
		}
	}
	return def.Agents[0].ID, &def.Agents[0].Brain
}

func agentBrainByID(def *schema.AppDefinition, id string) *schema.Brain {
	if def == nil {
		return nil
	}
	for i := range def.Agents {
		if def.Agents[i].ID == id {
			return &def.Agents[i].Brain
		}
	}
	return nil
}

const gwCatalogTTL = 15 * time.Minute

// gwModelReasoning mirrors the reasoning contract the gateway publishes per
// model on /v1/models: whether it reasons, HOW a caller asks for it (none |
// effort | budget | builtin), and the allowed effort levels.
type gwModelReasoning struct {
	Supported bool
	Type      string
	Levels    []string
}

var gwCatalog struct {
	mu           sync.Mutex
	at           time.Time
	kinds        map[string]string
	windows      map[string]int
	maxOutputs   map[string]int
	realModelIDs map[string]string
	descriptions map[string]string
	reasoning    map[string]gwModelReasoning
}

func (d *Daemon) gatewayModelKinds(ctx context.Context, bearer string) (map[string]string, error) {
	return d.gatewayModelKindsRefresh(ctx, bearer, false)
}

// gatewayModelKindsRefresh is gatewayModelKinds with an explicit force flag.
// force=true bypasses the TTL and re-fetches — used to re-check a model the
// cache reports as unknown before refusing it, so a catalog that changed within
// the TTL window (e.g. a provider credential briefly flapped, dropping and
// restoring its models) doesn't wrongly reject a real model for up to 15 min.
func (d *Daemon) gatewayModelKindsRefresh(ctx context.Context, bearer string, force bool) (map[string]string, error) {
	gwCatalog.mu.Lock()
	if !force && gwCatalog.kinds != nil && time.Since(gwCatalog.at) < gwCatalogTTL {
		k := gwCatalog.kinds
		gwCatalog.mu.Unlock()
		return k, nil
	}
	gwCatalog.mu.Unlock()

	base := ""
	if d.cfg != nil {
		base = strings.TrimRight(d.cfg.Workers.LLM.GatewayURL, "/")
	}
	if base == "" {
		return nil, fmt.Errorf("no gateway url configured")
	}
	base = strings.TrimSuffix(base, "/v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models?view=internal", nil)
	if err != nil {
		return nil, err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := (&http.Client{Timeout: 4 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gateway HTTP %d", resp.StatusCode)
	}
	var body struct {
		Data []struct {
			ID                string   `json:"id"`
			Kind              string   `json:"kind"`
			MaxContextTokens  int      `json:"max_context_tokens"`
			MaxOutputTokens   int      `json:"max_output_tokens"`
			RealModelID       string   `json:"real_model_id"`
			TokenizerHFRepo   string   `json:"tokenizer_hf_repo"`
			Description       string   `json:"description"`
			SupportsReasoning bool     `json:"supports_reasoning"`
			ReasoningType     string   `json:"reasoning_type"`
			ReasoningLevels   []string `json:"reasoning_levels"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	kinds := make(map[string]string, len(body.Data))
	windows := make(map[string]int, len(body.Data))
	maxOutputs := make(map[string]int, len(body.Data))
	realModelIDs := make(map[string]string, len(body.Data))
	descriptions := make(map[string]string, len(body.Data))
	reasoning := make(map[string]gwModelReasoning, len(body.Data))
	for _, m := range body.Data {
		kinds[m.ID] = m.Kind
		if m.MaxContextTokens > 0 {
			windows[m.ID] = m.MaxContextTokens
		}
		if m.MaxOutputTokens > 0 {
			maxOutputs[m.ID] = m.MaxOutputTokens
		}
		if m.TokenizerHFRepo != "" {
			realModelIDs[m.ID] = m.TokenizerHFRepo
		} else if m.RealModelID != "" {
			realModelIDs[m.ID] = m.RealModelID
		}
		if m.Description != "" {
			descriptions[m.ID] = m.Description
		}
		if m.SupportsReasoning {
			reasoning[m.ID] = gwModelReasoning{Supported: true, Type: m.ReasoningType, Levels: m.ReasoningLevels}
		}
	}
	gwCatalog.mu.Lock()
	gwCatalog.kinds, gwCatalog.windows, gwCatalog.maxOutputs = kinds, windows, maxOutputs
	gwCatalog.realModelIDs, gwCatalog.descriptions, gwCatalog.reasoning = realModelIDs, descriptions, reasoning
	gwCatalog.at = time.Now()
	gwCatalog.mu.Unlock()
	return kinds, nil
}

// gatewayModelMaxOutput returns the gateway-published per-request output
// ceiling for a model alias (0 = unknown). Mirrors gatewayModelWindow.
func (d *Daemon) gatewayModelMaxOutput(model string) int {
	if model == "" {
		return 0
	}
	gwCatalog.mu.Lock()
	defer gwCatalog.mu.Unlock()
	return gwCatalog.maxOutputs[model]
}

// gatewayModelReasoning returns the gateway-published reasoning contract for a
// model alias, and whether the alias was found in the catalog.
func (d *Daemon) gatewayModelReasoning(model string) (gwModelReasoning, bool) {
	if model == "" {
		return gwModelReasoning{}, false
	}
	gwCatalog.mu.Lock()
	defer gwCatalog.mu.Unlock()
	r, ok := gwCatalog.reasoning[model]
	return r, ok
}

func (d *Daemon) gatewayRealModelID(ctx context.Context, bearer, alias string) (string, bool) {
	if alias == "" {
		return "", false
	}
	gwCatalog.mu.Lock()
	real, ok := gwCatalog.realModelIDs[alias]
	stale := time.Since(gwCatalog.at) >= gwCatalogTTL
	gwCatalog.mu.Unlock()
	// A catalog entry ages like the rest of the catalog: a tokenizer named on the gateway later is picked up within the TTL.
	if ok && !stale {
		return real, true
	}
	if !stale && gwCatalog.kinds != nil {
		return "", false
	}
	if bearer == "" {
		return real, ok
	}
	if _, err := d.gatewayModelKinds(ctx, bearer); err != nil {
		return real, ok
	}
	gwCatalog.mu.Lock()
	real, ok = gwCatalog.realModelIDs[alias]
	gwCatalog.mu.Unlock()
	return real, ok
}

var windowWarm struct {
	mu       sync.Mutex
	inflight bool
	at       time.Time
}

// warmModelWindowEvery is how often a model the catalog does not know yet makes the runtime ask the gateway again.
const warmModelWindowEvery = time.Minute

// warmModelWindow fetches the gateway's catalog in the background when it does not know model's window yet: the turn never waits,
// and the next round reads the window, so the context guard can compact. At most one fetch at a time, one a minute.
func (d *Daemon) warmModelWindow(bearer, model string) {
	if bearer == "" || model == "" || d.gatewayModelWindow(model) > 0 {
		return
	}
	windowWarm.mu.Lock()
	if windowWarm.inflight || time.Since(windowWarm.at) < warmModelWindowEvery {
		windowWarm.mu.Unlock()
		return
	}
	windowWarm.inflight, windowWarm.at = true, time.Now()
	windowWarm.mu.Unlock()
	go func() {
		defer safego.Recover("server.warmModelWindow")
		defer func() {
			windowWarm.mu.Lock()
			windowWarm.inflight = false
			windowWarm.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := d.gatewayModelKindsRefresh(ctx, bearer, true); err != nil {
			d.logger.Warn("runtime: the gateway's model catalog could not be read; contexts are not compacted until it is", "model", model, "err", err.Error())
		}
	}()
}

func (d *Daemon) gatewayModelWindow(model string) int {
	if model == "" {
		return 0
	}
	gwCatalog.mu.Lock()
	defer gwCatalog.mu.Unlock()
	return gwCatalog.windows[model]
}

// resolveModelWindow warms the gateway catalog when needed and returns the
// best known window for model (gateway → yaml brainMax → 0).
func (d *Daemon) resolveModelWindow(ctx context.Context, bearer, model string, brainMax int) int {
	if model == "" {
		return 0
	}
	if w := d.gatewayModelWindow(model); w > 0 {
		return w
	}
	if bearer != "" {
		_, _ = d.gatewayModelKinds(ctx, bearer)
		if w := d.gatewayModelWindow(model); w > 0 {
			return w
		}
	}
	if brainMax > 0 {
		return brainMax
	}
	return 0
}

// resolveModelMaxOutput warms the gateway catalog when needed and returns the
// gateway-published per-request output ceiling for model (0 = unknown). Mirrors
// resolveModelWindow so the session persists the provider's real output cap
// when the client didn't pass one explicitly.
func (d *Daemon) resolveModelMaxOutput(ctx context.Context, bearer, model string) int {
	if model == "" {
		return 0
	}
	if o := d.gatewayModelMaxOutput(model); o > 0 {
		return o
	}
	if bearer != "" {
		_, _ = d.gatewayModelKinds(ctx, bearer)
		if o := d.gatewayModelMaxOutput(model); o > 0 {
			return o
		}
	}
	return 0
}

// warmModelWindowFor fetches the gateway catalogue for one user's model. The
// only reader allowed to go and ask; every other one hits the cache. Returns
// false for "unknown", which callers must not read as zero.
func (d *Daemon) warmModelWindowFor(userID, model string) bool {
	if d == nil || strings.TrimSpace(model) == "" {
		return false
	}
	if d.gatewayModelWindow(model) > 0 {
		return true
	}
	if strings.TrimSpace(userID) == "" || userID == "anonymous" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	token, err := d.accessTokenForUser(ctx, userID)
	if err != nil || token == "" {
		return false
	}
	if _, err := d.gatewayModelKinds(ctx, token); err != nil {
		return false
	}
	return d.gatewayModelWindow(model) > 0
}

// ensureSessionModelWindow persists EntryModelWindow for the session entry
// model when missing. Never writes a fabricated DefaultContextWindow.
func (d *Daemon) ensureSessionModelWindow(ctx context.Context, userID, appID, sid, bearer string) {
	if d == nil || d.sessionStore == nil || d.appMgr == nil || sid == "" || appID == "" {
		return
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return
	}
	snap := st.Snapshot()
	if snap.EntryModelWindow > 0 {
		return
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil {
		return
	}
	agentID, brain := resolveEntryAgent(def, snap.EntryAgent)
	if brain == nil || brain.Model == "" {
		return
	}
	model := brain.Model
	if ov := snap.ModelOverrides[agentID]; ov != "" {
		model = ov
	}
	brainMax := 0
	if brain.Context != nil {
		brainMax = brain.Context.MaxTokens
	}
	// Model override: yaml max belongs to the previous model.
	if ov := snap.ModelOverrides[agentID]; ov != "" && ov != brain.Model {
		brainMax = 0
	}
	w := d.resolveModelWindow(ctx, bearer, model, brainMax)
	if w <= 0 {
		return
	}
	if _, err := d.sessionStore.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventModelChanged,
		SessionID: sid,
		AppID:     appID,
		UserID:    userID,
		Meta: &sessionstore.MetaPayload{
			Model:            model,
			AgentID:          agentID,
			MaxContextTokens: w,
			WindowOnly:       true,
		},
	}); err != nil {
		d.logger.Warn("ensureSessionModelWindow: append failed",
			"sid", sid, "model", model, "err", err.Error())
		return
	}
	d.touchContext(sid)
}

func (d *Daemon) getSessionModel(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	appID := chi.URLParam(r, "app_id")
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	state.RLock()
	sessionEntry := state.EntryAgent
	overrides := make(map[string]string, len(state.ModelOverrides))
	maps.Copy(overrides, state.ModelOverrides)
	effortOverrides := make(map[string]string, len(state.EffortOverrides))
	maps.Copy(effortOverrides, state.EffortOverrides)
	sessionEffort := state.ReasoningEffort
	state.RUnlock()

	if bearer := d.resolveGatewayJWT(r); bearer != "" {
		go func() {
			defer safego.Recover("server.getSessionModel")
			_, _ = d.gatewayModelKinds(context.Background(), bearer)
		}()
	}

	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "manifest_failed", err.Error())
		return
	}
	entryID, _ := resolveEntryAgent(def, sessionEntry)
	byok := false
	if app, err := d.appMgr.GetApp(r.Context(), appID); err == nil && app != nil {
		byok = app.BYOK
	}

	agents := make([]map[string]any, 0, len(def.Agents))
	for i := range def.Agents {
		a := &def.Agents[i]
		ov := overrides[a.ID]
		effective := a.Brain.Model
		if ov != "" {
			effective = ov
		}
		effOv := effortOverrides[a.ID]
		effEffective := effOv
		if effEffective == "" {
			effEffective = sessionEffort
		}
		row := map[string]any{
			"agent":           a.ID,
			"role":            a.Role,
			"entry":           a.ID == entryID,
			"model":           effective,
			"override":        ov,
			"default":         a.Brain.Model,
			"declared":        a.Brain.Models,
			"kind":            a.Brain.Kind,
			"effort":          effEffective,
			"effort_override": effOv,
		}
		// Surface the gateway-published contract of the effective model so the
		// client can render the reasoning control (and its allowed levels) and
		// know the output ceiling. Advisory: empty until the catalog warms.
		if o := d.gatewayModelMaxOutput(effective); o > 0 {
			row["max_output_tokens"] = o
		}
		if rz, ok := d.gatewayModelReasoning(effective); ok {
			row["supports_reasoning"] = rz.Supported
			if rz.Type != "" {
				row["reasoning_type"] = rz.Type
			}
			if len(rz.Levels) > 0 {
				row["reasoning_levels"] = rz.Levels
			}
		} else {
			row["supports_reasoning"] = false
		}
		agents = append(agents, row)
	}
	editable := appmgr.BYOKEditable(def, !d.cfg.Server.Cloud)
	writeJSON(w, http.StatusOK, map[string]any{
		"entry":         entryID,
		"byok":          byok,
		"locked_byok":   !editable,
		"byok_editable": editable,
		"agents":        agents,
	})
}

func (d *Daemon) putSessionModel(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	var req struct {
		Agent            string `json:"agent"`
		Model            string `json:"model"`
		MaxContextTokens int    `json:"max_ctx_tokens"`
		MaxOutputTokens  int    `json:"max_output_tokens"`
		ReasoningEffort  string `json:"reasoning_effort"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	model := strings.TrimSpace(req.Model)
	agentID := strings.TrimSpace(req.Agent)

	state.RLock()
	sessionEntry := state.EntryAgent
	state.RUnlock()
	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "manifest_failed", err.Error())
		return
	}
	var brain *schema.Brain
	if agentID == "" {
		agentID, brain = resolveEntryAgent(def, sessionEntry)
	} else {
		brain = agentBrainByID(def, agentID)
	}
	if agentID == "" || brain == nil {
		writeError(w, http.StatusBadRequest, "agent_unknown", "no such agent in this app")
		return
	}

	var providerOverride string
	if model != "" {
		byok := false
		if app, err := d.appMgr.GetApp(r.Context(), appID); err == nil && app != nil {
			byok = app.BYOK
		}
		if byok {
			if model != brain.Model && !slices.Contains(brain.Models, model) {
				providerOverride = d.directVaultProvider(r.Context(), userID, model)
				if providerOverride == "" {
					writeError(w, http.StatusBadRequest, "model_not_declared",
						"direct mode: the model must be one declared in the agent brain or one of your own credentials")
					return
				}
			}
		} else if kinds, err := d.gatewayModelKinds(r.Context(), d.resolveGatewayJWT(r)); err == nil {
			k, ok := kinds[model]
			if !ok {
				// The cached catalog may be up to 15 min stale; a model missing
				// from it isn't proof it's gone. Force one fresh fetch before
				// refusing, so a real model is never rejected on a stale cache.
				if fresh, ferr := d.gatewayModelKindsRefresh(r.Context(), d.resolveGatewayJWT(r), true); ferr == nil {
					k, ok = fresh[model]
				}
				if !ok {
					writeError(w, http.StatusBadRequest, "model_unknown", "model not provided by the gateway")
					return
				}
			}
			if brain.Kind != "" && k != brain.Kind {
				writeError(w, http.StatusBadRequest, "kind_mismatch",
					fmt.Sprintf("model kind %q does not match the agent kind %q", k, brain.Kind))
				return
			}
		}
	}

	ctxApp, cancel := appendCtx(r.Context())
	defer cancel()
	if req.MaxContextTokens <= 0 {
		req.MaxContextTokens = d.resolveModelWindow(ctxApp, d.resolveGatewayJWT(r), model, 0)
	}
	if req.MaxOutputTokens <= 0 {
		req.MaxOutputTokens = d.resolveModelMaxOutput(ctxApp, d.resolveGatewayJWT(r), model)
	}
	maxCtx := req.MaxContextTokens
	if _, err := d.sessionStore.AppendDurable(ctxApp, sessionstore.Event{
		Type:      sessionstore.EventModelChanged,
		SessionID: sid,
		AppID:     appID,
		UserID:    userID,
		Meta:      &sessionstore.MetaPayload{Model: model, AgentID: agentID, Provider: providerOverride, MaxContextTokens: maxCtx, MaxOutputTokens: req.MaxOutputTokens, ReasoningEffort: strings.TrimSpace(req.ReasoningEffort)},
	}); err != nil {
		writeError(w, appendErrStatus(err), "append_failed", err.Error())
		return
	}
	if err := d.sessionStore.SyncMetaToDisk(sid); err != nil {
		d.logger.Warn("putSessionModel: sync meta failed", "sid", sid, "err", err.Error())
	}

	d.touchContext(sid)

	// Moving to a narrower model can put the session over the line without a
	// single new message. Compact against the SAME trigger the turn loop uses,
	// not the raw ceiling: waiting for a literal overflow left the session
	// above the point where the runtime would already have compacted.
	if maxCtx > 0 && d.compactor != nil {
		if st, err := d.sessionStore.State(sid); err == nil && st != nil {
			snap := st.Snapshot()
			trigger := contextsvc.CompactionTriggerPoint(maxCtx, d.sessionCompactionThreshold(snap))
			if trigger > 0 && snap.ContextTokens > trigger {
				jwt := d.resolveGatewayJWT(r)
				go func() {
					defer safego.Recover("server.putSessionModel")
					cctx := contextcompact.WithCause(llm.WithUserJWT(context.Background(), jwt),
						contextcompact.Cause{Reason: contextcompact.CauseModelChange, Measured: snap.ContextTokens, Trigger: trigger, Limit: maxCtx})
					if cerr := d.compactor.CompactSession(cctx, sid, "", 0); cerr != nil {
						d.logger.Warn("putSessionModel: reactive compaction failed",
							"sid", sid, "err", cerr.Error())
						return
					}
					// Publish what the session is now, rather than leave the
					// client on the figures from before the cut.
					d.touchContextSync(sid)
				}()
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"agent": agentID, "model": model})
}
