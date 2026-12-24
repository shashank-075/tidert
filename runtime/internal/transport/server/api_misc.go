package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/connector"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

func (d *Daemon) listApprovals(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())
	summaries, err := d.walkSessionMeta(appID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	type pending struct {
		SessionID  string         `json:"session_id"`
		ApprovalID string         `json:"approval_id"`
		Kind       string         `json:"kind"`
		CreatedAt  string         `json:"created_at"`
		ToolName   string         `json:"tool_name,omitempty"`
		ToolParams map[string]any `json:"tool_params,omitempty"`
		RiskLevel  string         `json:"risk_level,omitempty"`
		Payload    map[string]any `json:"payload,omitempty"`
		Summary    string         `json:"summary,omitempty"`
		Detail     string         `json:"detail,omitempty"`
		Question   string         `json:"question,omitempty"`
	}
	locale := UserLocale(userID)
	out := []pending{}
	for _, s := range summaries {
		st, err := d.sessionStore.State(s.SessionID)
		if err != nil {
			continue
		}
		st.RLock()
		for id, ap := range st.Approvals {
			if ap.Status != "" && ap.Status != "pending" {
				continue
			}
			if d.approvalRegistry != nil && !d.approvalRegistry.Live(id) && !answerableLater(ap.CreatedAt) {
				continue
			}
			summary, detail := humanApproval(ap.ToolName, ap.ToolParams, locale)
			params := ap.ToolParams
			payload := ap.Payload
			if d.appHidesWork(appID) {
				params = nil
				if ap.Kind != "question" && ap.Kind != "flow_node" && ap.Kind != "mode_switch" {
					shown := map[string]any{}
					for _, k := range []string{"card", "summary"} {
						if v, ok := payload[k].(string); ok && v != "" {
							shown[k] = v
						}
					}
					if len(shown) == 0 {
						payload = nil
					} else {
						payload = shown
					}
				}
			}
			out = append(out, pending{
				Summary:    summary,
				Detail:     detail,
				SessionID:  s.SessionID,
				ApprovalID: id,
				Kind:       ap.Kind,
				CreatedAt:  isoNano(ap.CreatedAt),
				ToolName:   ap.ToolName,
				ToolParams: params,
				RiskLevel:  ap.RiskLevel,
				Payload:    payload,
				Question:   map[bool]string{true: ap.Reason}[ap.Kind == "question"],
			})
		}
		st.RUnlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": out, "count": len(out)})
}

type resolveApprovalRequest struct {
	SessionID  string `json:"session_id"`
	ApprovalID string `json:"approval_id"`
	Action     string `json:"action"`
	Reason     string `json:"reason,omitempty"`
}

func (d *Daemon) resolveApproval(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	var req resolveApprovalRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.SessionID == "" || req.ApprovalID == "" || req.Action == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "session_id, approval_id, action required")
		return
	}
	st, err := d.requireOwnedSession(r.Context(), req.SessionID)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	st.RLock()
	_, belongsToSession := st.Approvals[req.ApprovalID]
	st.RUnlock()
	if !belongsToSession {
		writeError(w, http.StatusNotFound, "approval_not_found", "approval does not belong to this session")
		return
	}

	pendingKind, pendingQuestion := d.pendingRequest(req.SessionID, req.ApprovalID)
	typ := sessionstore.EventApprovalGranted
	switch req.Action {
	case "deny", "denied", "reject":
		typ = sessionstore.EventApprovalDenied
	}
	ev := sessionstore.Event{
		Type:      typ,
		SessionID: req.SessionID,
		AppID:     appID,
		UserID:    userIDOf(r.Context()),
		Approval: &sessionstore.ApprovalPayload{
			ID:     req.ApprovalID,
			Status: req.Action,
			Reason: req.Reason,
		},
	}
	seq, err := d.sessionStore.Append(r.Context(), ev)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "append_failed", err.Error())
		return
	}

	resolved := false
	if d.approvalRegistry != nil {
		result := approval.ResultApproved
		switch req.Action {
		case "denied", "deny", "reject":
			result = approval.ResultDenied
		case "approved_always":
			result = approval.ResultApprovedAlways
		}
		resolved = d.approvalRegistry.Resolve(req.ApprovalID, approval.Resolution{
			Result: result,
			Reason: req.Reason,
		})
	}
	resumed := false
	if !resolved {
		d.logger.Warn("approval resolve found no live waiter (stale/expired/superseded)",
			slog.String("approval_id", req.ApprovalID),
			slog.String("session_id", req.SessionID),
			slog.String("action", req.Action))
		if pendingKind == "question" {
			resumed = d.resumeOrphanQuestion(r.Context(), appID, req.SessionID, pendingQuestion, typ == sessionstore.EventApprovalGranted, req.Reason, d.resolveGatewayJWT(r))
		} else {
			resumed = d.resumeOrphanApproval(r.Context(), appID, req.SessionID, req.ApprovalID, typ == sessionstore.EventApprovalGranted, d.resolveGatewayJWT(r))
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":  req.SessionID,
		"approval_id": req.ApprovalID,
		"status":      req.Action,
		"resolved":    resolved,
		"resumed":     resumed,
		"seq":         seq,
	})
}

type secretSealer interface {
	Seal([]byte) (string, error)
	Open(string) ([]byte, error)
}

type secretStore struct {
	mu     sync.RWMutex
	data   map[string]map[string]map[string]string
	db     *gorm.DB
	sealer secretSealer
}

func newSecretStore() *secretStore {
	return &secretStore{data: map[string]map[string]map[string]string{}}
}

func newPersistedSecretStore(db *gorm.DB, sealer secretSealer) *secretStore {
	return &secretStore{
		data:   map[string]map[string]map[string]string{},
		db:     db,
		sealer: sealer,
	}
}

func (s *secretStore) persists() bool { return s.db != nil && s.sealer != nil }

func (s *secretStore) get(user, app, key string) (string, bool) {
	s.mu.RLock()
	if u, ok := s.data[user]; ok {
		if a, ok := u[app]; ok {
			if v, ok := a[key]; ok {
				s.mu.RUnlock()
				return v, true
			}
		}
	}
	s.mu.RUnlock()
	if !s.persists() {
		return "", false
	}
	var row models.UserAppSecret
	if err := s.db.Where("user_id = ? AND app_id = ? AND key = ?", user, app, key).
		First(&row).Error; err != nil {
		return "", false
	}
	plain, err := s.sealer.Open(row.Sealed)
	if err != nil {
		return "", false
	}
	v := string(plain)
	s.cacheSet(user, app, key, v)
	return v, true
}

func (s *secretStore) getAny(app, key string) (string, bool) {
	if s.persists() {
		var row models.UserAppSecret
		if err := s.db.Where("app_id = ? AND key = ?", app, key).First(&row).Error; err == nil {
			if plain, err := s.sealer.Open(row.Sealed); err == nil {
				return string(plain), true
			}
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, apps := range s.data {
		if a, ok := apps[app]; ok {
			if v, ok := a[key]; ok {
				return v, true
			}
		}
	}
	return "", false
}

func (s *secretStore) all(user, app string) map[string]string {
	out := map[string]string{}
	if s.persists() {
		var rows []models.UserAppSecret
		if err := s.db.Where("user_id = ? AND app_id = ?", user, app).Find(&rows).Error; err == nil {
			for _, r := range rows {
				out[r.Key] = "********"
			}
			return out
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if u, ok := s.data[user]; ok {
		if a, ok := u[app]; ok {
			for k := range a {
				out[k] = "********"
			}
		}
	}
	return out
}

// values returns the real values of a user's secrets for an app — server side
// only (app functions); all() is the masked listing for screens.
func (s *secretStore) values(user, app string) map[string]string {
	out := map[string]string{}
	for k := range s.all(user, app) {
		if v, ok := s.get(user, app, k); ok {
			out[k] = v
		}
	}
	return out
}

func (s *secretStore) set(user, app, key, value string) {
	s.cacheSet(user, app, key, value)
	if !s.persists() {
		return
	}
	sealed, err := s.sealer.Seal([]byte(value))
	if err != nil {
		slog.Error("secrets: a secret could not be sealed, it lives only until the daemon restarts", "user", user, "app", app, "key", key, "err", err.Error())
		return
	}
	row := models.UserAppSecret{UserID: user, AppID: app, Key: key, Sealed: sealed, UpdatedAt: time.Now().UTC()}
	if err := s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "app_id"}, {Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"sealed", "updated_at"}),
	}).Create(&row).Error; err != nil {
		slog.Error("secrets: a secret could not be saved, it lives only until the daemon restarts", "user", user, "app", app, "key", key, "err", err.Error())
	}
}

func (s *secretStore) cacheSet(user, app, key, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[user]; !ok {
		s.data[user] = map[string]map[string]string{}
	}
	if _, ok := s.data[user][app]; !ok {
		s.data[user][app] = map[string]string{}
	}
	s.data[user][app][key] = value
}

func (s *secretStore) delete(user, app, key string) bool {
	s.mu.Lock()
	if u, ok := s.data[user]; ok {
		if a, ok := u[app]; ok {
			delete(a, key)
		}
	}
	s.mu.Unlock()
	if !s.persists() {
		return true
	}
	res := s.db.Where("user_id = ? AND app_id = ? AND key = ?", user, app, key).
		Delete(&models.UserAppSecret{})
	return res.Error == nil && res.RowsAffected > 0
}

func (d *Daemon) ensureSecretStore() *secretStore {
	d.secretsOnce.Do(func() {
		if d.secrets == nil {
			d.secrets = newSecretStore()
		}
	})
	return d.secrets
}

func (d *Daemon) requiredSecrets(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	uid := userIDOf(r.Context())

	app, err := d.appMgr.Get(r.Context(), appID)
	if err != nil || app == nil || app.BundleDir == "" {
		writeJSON(w, http.StatusOK, map[string]any{"missing_count": 0, "secrets": []any{}, "unused_keys": []any{}})
		return
	}
	required, err := appmgr.ReadRequiredSecrets(app.BundleDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "required_secrets_failed", err.Error())
		return
	}
	stored := d.ensureSecretStore().all(uid, appID)

	// Channel-provider secrets (e.g. a Telegram/Discord {{secret.token}} declared
	// inside tools.modules.channels.config.providers) are handled by the dedicated
	// channel step, which arms the trigger on save. They must NOT also surface as
	// generic "required secrets" — that showed the token in two places and the
	// requirement form's save didn't arm the channel.
	channelKeys := channelSecretKeysForApp(app)

	type requiredSecret struct {
		Key           string   `json:"key"`
		UsedBy        []string `json:"used_by"`
		IsSet         bool     `json:"is_set"`
		ReferenceType string   `json:"reference_type"`
		Provider      *string  `json:"provider"`
		Providers     []string `json:"providers"`
		AgentIDs      []string `json:"agent_ids"`
		LLM           bool     `json:"llm"`
	}
	secrets := make([]requiredSecret, 0, len(required))
	requiredNames := map[string]bool{}
	for _, ref := range required {
		if channelKeys[ref.Name] {
			continue // owned by the channel step, not a generic requirement
		}
		requiredNames[ref.Name] = true
		isSet := false
		if ref.Kind == "env" {
			_, isSet = os.LookupEnv(ref.Name)
		} else {
			_, isSet = stored[ref.Name]
		}
		secrets = append(secrets, requiredSecret{
			Key: ref.Name, UsedBy: []string{}, IsSet: isSet,
			ReferenceType: ref.Kind, Providers: []string{}, AgentIDs: []string{}, LLM: ref.LLM,
		})
	}
	unused := make([]string, 0)
	for k := range stored {
		if !requiredNames[k] {
			unused = append(unused, k)
		}
	}
	missing := 0
	for _, s := range secrets {
		if !s.IsSet {
			missing++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"missing_count": missing,
		"secrets":       secrets,
		"unused_keys":   unused,
		"connectors":    d.requiredConnectorStates(r.Context(), app, uid),
	})
}

type requiredConnectorState struct {
	Name           string `json:"name"`
	Configured     bool   `json:"configured"`
	NeedsReconnect bool   `json:"needs_reconnect"`
}

// requiredConnectorStates lists the connectors this app declares it NEEDS via
// tools.modules.connector.constraints.required, each with whether this user has
// it connected+associated. Drives the first-run setup form. Never blocking - a
// missing connector degrades gracefully at call time, it never gates chat.
func (d *Daemon) requiredConnectorStates(ctx context.Context, app *appmgr.RuntimeApp, userID string) []requiredConnectorState {
	if app == nil || app.Definition == nil {
		return []requiredConnectorState{}
	}
	names := manifestRequiredConnectors(app.Definition)
	out := make([]requiredConnectorState, 0, len(names))
	if len(names) == 0 {
		return out
	}
	// Resolve per-user connected+associated state from the Hub. On any error the
	// connectors just show as not-configured (the form still prompts for them).
	usable := map[string]bool{}
	if client, ok := connector.NewClient(); ok {
		if items, err := client.Connectors(ctx, userID, app.Definition.App.AppID); err == nil {
			for _, it := range items {
				usable[it.ID] = it.State != nil && it.State.Usable
			}
		}
	}
	for _, n := range names {
		out = append(out, requiredConnectorState{Name: n, Configured: usable[n]})
	}
	return out
}

func (d *Daemon) listSecrets(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	// Per-user: reads only THIS user's secrets (keyed by uid). Gate on app usage,
	// not ownership, so users of a builtin can see their own values.
	if !d.requirePerUserSecretAccess(w, r) {
		return
	}
	uid := userIDOf(r.Context())
	all := d.ensureSecretStore().all(uid, appID)
	writeJSON(w, http.StatusOK, map[string]any{"secrets": all, "count": len(all)})
}

func (d *Daemon) getSecret(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if !d.requirePerUserSecretAccess(w, r) {
		return
	}
	key := chi.URLParam(r, "key")
	uid := userIDOf(r.Context())
	if _, ok := d.ensureSecretStore().get(uid, appID, key); !ok {
		writeError(w, http.StatusNotFound, "not_found", "secret not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "value": "********", "configured": true})
}

type setSecretsRequest map[string]string

func (d *Daemon) setSecrets(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	// Per-user secrets (stored keyed by uid): any user who can USE the app may set
	// their OWN — required for builtin background apps where the user pastes their
	// own channel token (Telegram/Discord). Owner-only would 403 every non-owner,
	// which is wrong for a per-user credential and blocks builtins entirely.
	if !d.requirePerUserSecretAccess(w, r) {
		return
	}
	uid := userIDOf(r.Context())
	var req setSecretsRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	s := d.ensureSecretStore()
	for k, v := range req {
		if v == secretSentinel || v == "********" {
			continue
		}
		s.set(uid, appID, k, v)
	}
	d.repushChannelTriggers(appID, uid, bearerToken(r))
	writeJSON(w, http.StatusOK, map[string]any{"updated": len(req)})
}

const bgAuthApp = "__bg_auth__"
const bgAuthKey = "refresh_token"

// provisionAppTriggers creates the CURRENT user's own per-user triggers for an
// app (armed under their account, keyed by their uid). This is how a user "turns
// on" a cron/rss app they didn't author: a builtin is server-seeded ownerless
// (dormant), so without this a non-owner has no trigger of their own to run or
// schedule. Gated on app visibility (any user who can use the app); the triggers
// are bound to THIS user, so it only ever provisions their own. Synchronous so
// the caller can immediately read back the freshly-armed trigger.
func (d *Daemon) provisionAppTriggers(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if !d.appVisibleGate(w, r, appID) {
		return
	}
	uid := userIDOf(r.Context())
	if uid == "" || uid == "anonymous" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "sign in to enable this app")
		return
	}
	ra, err := d.appMgr.Get(r.Context(), appID)
	if err != nil || ra == nil || ra.Meta == nil {
		writeError(w, appMgrErrStatus(err), "app_not_found", "app not found")
		return
	}
	apiKey := d.ensureBackgroundAPIKey(uid, bearerToken(r))
	refresh, _ := d.ensureSecretStore().get(uid, bgAuthApp, bgAuthKey)
	d.pushTriggersAs(r.Context(), ra.Meta, uid, refresh, apiKey)
	writeJSON(w, http.StatusOK, map[string]any{"provisioned": true})
}

func (d *Daemon) repushChannelTriggers(appID, userID, accessToken string) {
	if d.cfg.Background.OpsURL == "" {
		return
	}
	apiKey := d.ensureBackgroundAPIKey(userID, accessToken)
	refresh, _ := d.ensureSecretStore().get(userID, bgAuthApp, bgAuthKey)
	go func() {
		defer safego.Recover("server.repushChannelTriggers")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if ra, err := d.appMgr.Get(ctx, appID); err == nil && ra != nil && ra.Meta != nil {
			d.pushTriggersAs(ctx, ra.Meta, userID, refresh, apiKey)
		}
	}()
}

func (d *Daemon) setBackgroundToken(w http.ResponseWriter, r *http.Request) {
	uid := userIDOf(r.Context())
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if body.RefreshToken == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "refresh_token required")
		return
	}
	d.ensureSecretStore().set(uid, bgAuthApp, bgAuthKey, body.RefreshToken)
	if uid != "" && uid != "anonymous" {
		if tok := bearerToken(r); tok != "" && !strings.HasPrefix(tok, apiKeyPrefix) {
			safego.Go("server.ensureBackgroundAPIKey", func() { d.ensureBackgroundAPIKey(uid, tok) })
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"stored": true})
}

type setSecretRequest struct {
	Value string `json:"value"`
}

func (d *Daemon) setSecret(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	// Per-user secret: gate on "can this user use the app", not ownership — the
	// value is stored keyed by THIS user's id below, so it's always their own.
	if !d.requirePerUserSecretAccess(w, r) {
		return
	}
	key := chi.URLParam(r, "key")
	uid := userIDOf(r.Context())
	var req setSecretRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Value != secretSentinel && req.Value != "********" {
		d.ensureSecretStore().set(uid, appID, key, req.Value)
	}
	d.repushChannelTriggers(appID, uid, bearerToken(r))
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "updated": true})
}

func (d *Daemon) deleteSecret(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	// Per-user: deletes only THIS user's secret (keyed by uid).
	if !d.requirePerUserSecretAccess(w, r) {
		return
	}
	key := chi.URLParam(r, "key")
	uid := userIDOf(r.Context())
	if !d.ensureSecretStore().delete(uid, appID, key) {
		writeError(w, http.StatusNotFound, "not_found", "secret not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "deleted": true})
}

func (d *Daemon) diagnostics(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	uid := userIDOf(r.Context())
	summaries, _ := d.walkSessionMeta(appID, uid)
	flusherStats := d.sessionFlusher.Stats()
	busStats := d.sessionStore.Stats()
	bridgeStats := d.bridge.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"app_id":      appID,
		"instance_id": d.envelopeBuilder.InstanceID,
		"sessions": map[string]any{
			"total_for_user": len(summaries),
		},
		"flusher": map[string]any{
			"written":    flusherStats.TotalWritten,
			"dropped":    flusherStats.TotalDropped,
			"batches":    flusherStats.TotalBatches,
			"queued":     flusherStats.TotalQueued,
			"fd_cached":  flusherStats.TotalFDCached,
			"num_shards": d.sessionFlusher.NumShards(),
		},
		"bus": map[string]any{
			"append_total":     busStats.AppendTotal,
			"append_errors":    busStats.AppendErrors,
			"dropped":          busStats.Dropped,
			"notify_total":     busStats.NotifyTotal,
			"callback_panics":  busStats.CallbackPanics,
			"subscriber_drops": busStats.SubscriberDrops,
			"subscriber_kicks": busStats.SubscriberKicks,
			"states_loaded":    busStats.StatesLoaded,
			"states_evicted":   busStats.StatesEvicted,
			"subscriptions":    busStats.Subscriptions,
		},
		"bridge": map[string]any{
			"connects":         bridgeStats.Connects,
			"disconnects":      bridgeStats.Disconnects,
			"auth_rejected":    bridgeStats.AuthRejected,
			"emits":            bridgeStats.Emits,
			"emit_errors":      bridgeStats.EmitErrors,
			"drops_no_routing": bridgeStats.DropsNoRouting,
			"actions":          bridgeStats.Actions,
			"actions_rejected": bridgeStats.ActionsRejected,
			"live_clients":     bridgeStats.LiveClients,
		},
		"runtime_go": map[string]any{
			"goroutines": runtime.NumGoroutine(),
			"go_version": runtime.Version(),
			"goos":       runtime.GOOS,
			"goarch":     runtime.GOARCH,
		},
		"now": time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (d *Daemon) appStatus(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	ra, err := d.appMgr.Get(r.Context(), appID)
	switch {
	case errors.Is(err, appmgr.ErrAppDisabled):
		writeJSON(w, http.StatusOK, map[string]any{
			"app_id": appID,
			"status": "disabled",
			"checks": map[string]bool{"enabled": false},
		})
		return
	case err != nil || ra == nil:
		writeError(w, appMgrErrStatus(err), "app_not_found", "no app "+appID)
		return
	}
	secrets := daemonAppSecrets{store: d.ensureSecretStore(), owner: d.appOwner}
	uid := userIDOf(r.Context())
	keysSet := true
	missing := []string{}
	if ra.Definition != nil {
		for _, a := range ra.Definition.Agents {
			key := brainSecretName(a.Brain.Config)
			if key == "" {
				continue
			}
			if _, ok := secrets.GetForUser(uid, appID, key); !ok {
				keysSet = false
				if !slices.Contains(missing, key) {
					missing = append(missing, key)
				}
			}
		}
	}
	status := "ready"
	switch {
	case ra.Definition == nil:
		status = "not compiled"
	case !keysSet:
		status = "missing model key"
	}
	out := map[string]any{
		"app_id": appID,
		"status": status,
		"checks": map[string]bool{
			"enabled":    true,
			"compiled":   ra.Definition != nil,
			"model_keys": keysSet,
		},
	}
	if len(missing) > 0 {
		out["missing_secrets"] = missing
	}
	writeJSON(w, http.StatusOK, out)
}

var brainSecretRef = regexp.MustCompile(`^\{\{\s*secret\.([A-Za-z0-9_]+)\s*\}\}$`)

func brainSecretName(cfg map[string]any) string {
	v, _ := cfg["api_key"].(string)
	if m := brainSecretRef.FindStringSubmatch(strings.TrimSpace(v)); m != nil {
		return m[1]
	}
	return ""
}

func (d *Daemon) appErrors(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	uid := userIDOf(r.Context())
	limit := parseIntQuery(r, "limit", 100)
	summaries, _ := d.walkSessionMeta(appID, uid)
	type errEntry struct {
		SessionID string `json:"session_id"`
		Seq       uint64 `json:"seq"`
		Ts        string `json:"ts"`
		Code      string `json:"code,omitempty"`
		Message   string `json:"message"`
		Fatal     bool   `json:"fatal,omitempty"`
	}
	out := []errEntry{}
	for _, s := range summaries {
		state, err := d.sessionStore.State(s.SessionID)
		if err != nil {
			continue
		}
		state.RLock()
		for _, e := range state.Errors {
			out = append(out, errEntry{
				SessionID: s.SessionID,
				Seq:       e.Seq,
				Ts:        isoNano(e.TsUnixNano),
				Code:      e.Code,
				Message:   e.Message,
				Fatal:     e.Fatal,
			})
			if len(out) >= limit {
				break
			}
		}
		state.RUnlock()
		if len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"errors": out, "count": len(out)})
}

func (d *Daemon) uiConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"theme":        "default",
		"capabilities": d.envelopeBuilder.Capabilities,
		"instance_id":  d.envelopeBuilder.InstanceID,
		"socket_path":  "/socket.io/",
		"socket_ns":    "/events",
	})
}

func (d *Daemon) deployStatus(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	writeJSON(w, http.StatusOK, map[string]any{
		"app_id":     appID,
		"deployed":   true,
		"status":     "ok",
		"last_check": time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (d *Daemon) daemonStats(w http.ResponseWriter, r *http.Request) {
	if !d.requireDaemonAdmin(w, r) {
		return
	}
	flusher := d.sessionFlusher.Stats()
	bus := d.sessionStore.Stats()
	bridge := d.bridge.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"instance_id":   d.envelopeBuilder.InstanceID,
		"now":           time.Now().UTC().Format(time.RFC3339Nano),
		"goroutines":    runtime.NumGoroutine(),
		"flusher_stats": flusher,
		"bus_stats":     bus,
		"bridge_stats":  bridge,
	})
}

const answerableFor = 14 * 24 * time.Hour

func answerableLater(createdAtNano int64) bool {
	return createdAtNano > 0 && time.Since(time.Unix(0, createdAtNano)) < answerableFor
}
