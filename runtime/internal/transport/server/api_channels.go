package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tidert/tidert/runtime/internal/application/appmgr"
)

var channelSecretRe = regexp.MustCompile(`\{\{\s*secret\.([A-Za-z0-9_]+)\s*\}\}`)

type channelSecretField struct {
	Key string `json:"key"`
	Set bool   `json:"set"`
}

type channelSecretsEntry struct {
	Provider string               `json:"provider"`
	Adapter  string               `json:"adapter"`
	Secrets  []channelSecretField `json:"secrets"`
}

func (d *Daemon) appChannelSecrets(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	uid := userIDOf(r.Context())
	if !d.appVisibleGate(w, r, appID) {
		return
	}

	ra, err := d.appMgr.Get(r.Context(), appID)
	if err != nil || ra == nil || ra.Definition == nil || ra.Definition.Tools == nil {
		writeJSON(w, http.StatusOK, map[string]any{"channels": []any{}, "count": 0})
		return
	}
	block, ok := ra.Definition.Tools.Modules["channels"]
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"channels": []any{}, "count": 0})
		return
	}
	providers, _ := block.Config["providers"].(map[string]any)

	store := d.ensureSecretStore()
	// Set when this app has a webhook whose auth key is ready for this user —
	// whether just auto-generated or already present. Drives a per-user trigger
	// (re)registration so the webhook route + secret exist in the background;
	// makes Setup self-healing for keys generated before this push existed.
	haveWebhookSecret := false
	out := make([]channelSecretsEntry, 0, len(providers))
	for name, raw := range providers {
		pm, _ := raw.(map[string]any)
		if pm == nil {
			continue
		}
		adapter, _ := pm["adapter"].(string)
		keys := map[string]struct{}{}
		collectSecretKeys(pm["config"], keys)
		collectSecretKeys(pm["conversation"], keys)

		fields := make([]channelSecretField, 0, len(keys))
		for k := range keys {
			_, set := store.get(uid, appID, k)
			// A webhook auth key is an INBOUND token we own — not a third-party
			// credential — so there is nothing for the user to look up or invent.
			// Auto-generate one on first read: the user never fills a field, the
			// trigger can register immediately, and Setup just shows the key to
			// paste into their form. Only for the "webhook" adapter — every other
			// adapter (telegram, slack, gmail…) carries a real external secret
			// that only the user can supply, and must never be fabricated.
			if !set && adapter == "webhook" && uid != "" && uid != "anonymous" {
				if gen, err := randomSecret(); err == nil && gen != "" {
					store.set(uid, appID, k, gen)
					set = true
				}
			}
			if adapter == "webhook" && set && uid != "" && uid != "anonymous" {
				haveWebhookSecret = true
			}
			fields = append(fields, channelSecretField{Key: k, Set: set})
		}
		sort.Slice(fields, func(i, j int) bool { return fields[i].Key < fields[j].Key })
		out = append(out, channelSecretsEntry{Provider: name, Adapter: adapter, Secrets: fields})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	// A freshly auto-generated webhook key only matters once the trigger that
	// checks it is registered in the background — otherwise a test POST hits a
	// route with no configured secret and comes back 401. Register it now, the
	// same per-user push setSecret does after a manual save.
	if haveWebhookSecret {
		d.repushChannelTriggers(appID, uid, bearerToken(r))
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out, "count": len(out)})
}

func (d *Daemon) validOpsCaller(r *http.Request) bool {
	got := strings.TrimSpace(r.Header.Get("X-Tide-Ops-Token"))
	if got == "" {
		return false
	}
	want := ""
	if d.cfg != nil {
		want = strings.TrimSpace(d.cfg.Background.OpsToken)
	}
	if want == "" {
		want = strings.TrimSpace(os.Getenv("TIDE_BG_OPS_TOKEN"))
	}
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// declaredChannelSecret says which adapter reads a secret, and whether a channel plugin does.
func (d *Daemon) declaredChannelSecret(ctx context.Context, appID, key string) (adapter string, plugin, declared bool) {
	if d.appMgr == nil || appID == "" || key == "" {
		return "", false, false
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil || def.Tools == nil {
		return "", false, false
	}
	block, ok := def.Tools.Modules["channels"]
	if !ok {
		return "", false, false
	}
	providers, _ := block.Config["providers"].(map[string]any)
	for _, raw := range providers {
		pm, _ := raw.(map[string]any)
		if pm == nil {
			continue
		}
		keys := map[string]struct{}{}
		collectSecretKeys(pm["config"], keys)
		collectSecretKeys(pm["conversation"], keys)
		if _, found := keys[key]; found {
			adapter, _ := pm["adapter"].(string)
			channel, _ := pm["channel"].(string)
			return adapter, channel != "", true
		}
	}
	return "", false, false
}

func (d *Daemon) appChannelSecretValue(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if appID == bgAuthApp || strings.HasPrefix(appID, "__") {
		writeError(w, http.StatusNotFound, "app_not_found", "app not found")
		return
	}
	key := r.URL.Query().Get("key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "key query param required")
		return
	}
	isService := d.validOpsCaller(r) || callerCanImpersonate(ClaimsOf(r.Context()))
	if !isService {
		if !d.requirePerUserSecretAccess(w, r) {
			return
		}
	}
	uid := userIDOf(r.Context())
	if !isService && (uid == "" || uid == "anonymous") {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	adapter, plugin, declared := d.declaredChannelSecret(r.Context(), appID, key)
	if !declared {
		writeError(w, http.StatusNotFound, "not_found", "channel secret key is not declared by this app")
		return
	}
	if !isService && adapter != "webhook" {
		writeError(w, http.StatusForbidden, "forbidden", "external channel credentials are write-only")
		return
	}
	if isService && plugin {
		// One instance serves everyone who writes to it, with the secrets of the app's owner.
		if ra, err := d.appMgr.Get(r.Context(), appID); err == nil && ra != nil && ra.Meta != nil && ra.Meta.OwnerUserID != "" {
			uid = ra.Meta.OwnerUserID
		}
	}
	v, _ := d.ensureSecretStore().get(uid, appID, key)
	if v == secretSentinel {
		v = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"value": v})
}

// appChannelsHealth returns channel readiness hints for the background Setup UI.
// Includes the public webhook base URL AND this user's unique inbound path, so
// the Setup can show a per-user URL to paste into forms / curl. The per-user
// path (…/<declared base>/<token>) is what isolates one user's webhook from
// another's; the token is durable (user_app_secret), created here on demand so
// the URL is always available even before the first trigger push.
func (d *Daemon) appChannelsHealth(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	uid := userIDOf(r.Context())
	base := d.webhookBaseURL()
	resp := map[string]any{
		"app_id":           appID,
		"webhook_base_url": base,
		"configured":       base != "",
	}
	if uid != "" && uid != "anonymous" {
		if wpath := d.perUserWebhookPath(r.Context(), appID, uid); wpath != "" {
			resp["webhook_path"] = wpath
			// Opening Setup/Channels is the moment a user adopts this webhook:
			// make sure their per-user trigger is actually armed in the background
			// (the URL is useless until the path is registered). Idempotent and
			// per-user; runs off the api_key secret gate that no longer applies
			// now that the URL token is the credential.
			d.repushChannelTriggers(appID, uid, bearerToken(r))
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// perUserWebhookPath builds this user's unique inbound path for an app's webhook
// channel: the declared inbound_path plus their durable route token. Returns ""
// when the app declares no webhook channel.
func (d *Daemon) perUserWebhookPath(ctx context.Context, appID, userID string) string {
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil || def.Tools == nil {
		return ""
	}
	block, ok := def.Tools.Modules["channels"]
	if !ok {
		return ""
	}
	providers, _ := block.Config["providers"].(map[string]any)
	for _, raw := range providers {
		pm, _ := raw.(map[string]any)
		if pm == nil || pm["adapter"] != "webhook" {
			continue
		}
		token := d.ensureWebhookRouteToken(ctx, userID, appID)
		if token == "" {
			return ""
		}
		// Same canonical shape the trigger registers with: /hook/<app>/<token>.
		return webhookInboundPath(appID, token)
	}
	return ""
}

func (d *Daemon) webhookBaseURL() string {
	if d.cfg != nil {
		if u := strings.TrimRight(strings.TrimSpace(d.cfg.Background.PublicURL), "/"); u != "" {
			return u
		}
		if u := strings.TrimRight(strings.TrimSpace(d.cfg.Background.OpsURL), "/"); u != "" {
			return u
		}
	}
	if u := strings.TrimRight(strings.TrimSpace(os.Getenv("TIDE_BG_PUBLIC_URL")), "/"); u != "" {
		return u
	}
	if addr := strings.TrimSpace(os.Getenv("TIDE_BG_HTTP_ADDR")); addr != "" {
		if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
			return strings.TrimRight(addr, "/")
		}
		return "http://" + strings.TrimRight(addr, "/")
	}
	return "http://127.0.0.1:8090"
}

// webhookInternalBaseURL is used for daemon→background POSTs (Setup Send test).
// Prefer loopback ops_url so we never depend on hairpin NAT through the public
// reverse proxy; the UI still shows webhookBaseURL() (public_url) to clients.
// webhookTarget joins a path to the webhook server's address and refuses one that would lead to another host, such as
// "@169.254.169.254/".
func webhookTarget(base, path string) (string, bool) {
	b, err := url.Parse(base)
	if err != nil || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return "", false
	}
	t, err := url.Parse(base + path)
	if err != nil || t.Scheme != b.Scheme || t.Host != b.Host || t.User != nil {
		return "", false
	}
	return t.String(), true
}

func (d *Daemon) webhookInternalBaseURL() string {
	if d.cfg != nil {
		if u := strings.TrimRight(strings.TrimSpace(d.cfg.Background.OpsURL), "/"); u != "" {
			return u
		}
	}
	if addr := strings.TrimSpace(os.Getenv("TIDE_BG_HTTP_ADDR")); addr != "" {
		if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
			return strings.TrimRight(addr, "/")
		}
		return "http://" + strings.TrimRight(addr, "/")
	}
	return "http://127.0.0.1:8090"
}

// appChannelTest POSTs a payload to this app's inbound webhook via the daemon
// (server-side), so the Setup UI can prove form → BG → job without browser CORS.
func (d *Daemon) appChannelTest(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	uid := userIDOf(r.Context())
	if uid == "" || uid == "anonymous" {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if !d.appVisibleGate(w, r, appID) {
		return
	}

	var body struct {
		Payload   map[string]any `json:"payload"`
		Path      string         `json:"path"`
		SecretKey string         `json:"secret_key"`
		Provider  string         `json:"provider"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	// A provider name routes to a real credential check (telegram getMe,
	// discord /users/@me, ...) instead of the webhook smoke test below - see
	// channelTokenValidators. Only wired for adapters with a validator; any
	// other adapter (including webhook itself) falls through unchanged.
	if body.Provider != "" {
		if ok := d.testChannelProviderToken(w, r, appID, body.Provider); ok {
			return
		}
	}

	inboundPath, secretKey := d.webhookChannelMeta(r.Context(), appID)
	if body.Path != "" {
		if body.Path != inboundPath && body.Path != d.perUserWebhookPath(r.Context(), appID, uid) {
			writeError(w, http.StatusBadRequest, "bad_request", "path must be this app's webhook path")
			return
		}
		inboundPath = body.Path
	}
	if body.SecretKey != "" {
		secretKey = body.SecretKey
	}
	// The webhook primitive derives a per-user path (/hook/<app_id>/<token>) and
	// apps no longer declare inbound_path, so webhookChannelMeta returns empty.
	// Fall back to this user's own inbound path — the same URL Setup/Channels
	// shows them — so "Send test" hits their real, armed webhook.
	if inboundPath == "" {
		inboundPath = d.perUserWebhookPath(r.Context(), appID, uid)
	}
	if inboundPath == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "no webhook inbound_path on this app")
		return
	}

	// secretKey is only non-empty when the webhook's own config declares a
	// {{secret.X}} placeholder (Auth: api_key). Auth: none webhooks - the
	// default for a fresh app - have no secret to require here.
	var apiKey string
	if secretKey != "" {
		var ok bool
		apiKey, ok = d.ensureSecretStore().get(uid, appID, secretKey)
		if !ok || apiKey == "" || apiKey == secretSentinel {
			writeError(w, http.StatusBadRequest, "bad_request", "webhook secret not set for your account")
			return
		}
	}

	payload := body.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	if _, has := payload["user_id"]; !has {
		payload["user_id"] = uid
	}
	if id, _ := payload["id"].(string); id == "" {
		payload["id"] = fmt.Sprintf("lead-setup-%d", time.Now().UnixMilli())
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}

	url, ok := webhookTarget(d.webhookInternalBaseURL(), inboundPath)
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "path must be a path of the webhook server")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		writeError(w, http.StatusBadGateway, "bad_gateway", err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
	}
	if id, _ := payload["id"].(string); id != "" {
		req.Header.Set("X-Delivery-ID", id)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "bad_gateway",
			fmt.Sprintf("background webhook unreachable at %s: %v", url, err))
		return
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	writeJSON(w, http.StatusOK, map[string]any{
		// Webhook adapters enqueue with 202 Accepted; treat only that as a
		// successful Setup smoke (2xx alone could mask a wrong path).
		"ok":           resp.StatusCode == http.StatusAccepted,
		"status":       resp.StatusCode,
		"url":          url,
		"delivery_id":  payload["id"],
		"response":     strings.TrimSpace(string(respBody)),
		"content_type": resp.Header.Get("Content-Type"),
	})
}

func (d *Daemon) webhookChannelMeta(ctx context.Context, appID string) (inboundPath, secretKey string) {
	ra, err := d.appMgr.Get(ctx, appID)
	if err != nil || ra == nil || ra.Definition == nil || ra.Definition.Tools == nil {
		return "", ""
	}
	block, ok := ra.Definition.Tools.Modules["channels"]
	if !ok {
		return "", ""
	}
	providers, _ := block.Config["providers"].(map[string]any)
	for _, raw := range providers {
		pm, _ := raw.(map[string]any)
		if pm == nil {
			continue
		}
		adapter, _ := pm["adapter"].(string)
		if !strings.EqualFold(adapter, "webhook") {
			continue
		}
		cfg, _ := pm["config"].(map[string]any)
		if cfg == nil {
			continue
		}
		path, _ := cfg["inbound_path"].(string)
		if path == "" {
			continue
		}
		keys := map[string]struct{}{}
		collectSecretKeys(cfg, keys)
		for k := range keys {
			secretKey = k
			break
		}
		return path, secretKey
	}
	return "", ""
}

// channelProviderConfig looks up one named provider under
// tools.modules.channels.config.providers, regardless of adapter - the
// generalized form of webhookChannelMeta's lookup, for any adapter that
// needs its own config rather than just the webhook inbound_path.
func (d *Daemon) channelProviderConfig(ctx context.Context, appID, provider string) (adapter string, cfg map[string]any, ok bool) {
	ra, err := d.appMgr.Get(ctx, appID)
	if err != nil || ra == nil || ra.Definition == nil || ra.Definition.Tools == nil {
		return "", nil, false
	}
	block, hasBlock := ra.Definition.Tools.Modules["channels"]
	if !hasBlock {
		return "", nil, false
	}
	providers, _ := block.Config["providers"].(map[string]any)
	raw, has := providers[provider]
	if !has {
		return "", nil, false
	}
	pm, _ := raw.(map[string]any)
	if pm == nil {
		return "", nil, false
	}
	adapter, _ = pm["adapter"].(string)
	cfg, _ = pm["config"].(map[string]any)
	return adapter, cfg, true
}

// channelTokenValidators checks a resolved bot/API token is actually
// accepted by the platform it's for, before the author ever tries to arm
// the trigger. Keyed by adapter name so a future entry (Slack, ...) is one
// function + one map line, not a new endpoint - its own connection check
// (auth.test) also takes a single bearer token, so this signature holds.
var channelTokenValidators = map[string]func(ctx context.Context, token string) (detail string, err error){
	"telegram": validateTelegramToken,
	"discord":  validateDiscordToken,
}

// Overridable in tests so validateTelegramToken/validateDiscordToken can be
// pointed at an httptest.Server instead of the real platform.
var (
	telegramAPIBase = "https://api.telegram.org"
	discordAPIBase  = "https://discord.com/api/v10"
)

func validateTelegramToken(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		telegramAPIBase+"/bot"+url.PathEscape(token)+"/getMe", nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach api.telegram.org: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		OK     bool `json:"ok"`
		Result struct {
			Username string `json:"username"`
		} `json:"result"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		return "", fmt.Errorf("telegram getMe: unreadable response (HTTP %d)", resp.StatusCode)
	}
	if !out.OK {
		if out.Description != "" {
			return "", fmt.Errorf("telegram rejected this token: %s", out.Description)
		}
		return "", fmt.Errorf("telegram rejected this token (HTTP %d)", resp.StatusCode)
	}
	return "Connected as @" + out.Result.Username, nil
}

func validateDiscordToken(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discordAPIBase+"/users/@me", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bot "+token)
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("could not reach discord.com: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return "", fmt.Errorf("discord rejected this token (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Username      string `json:"username"`
		Discriminator string `json:"discriminator"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		return "", fmt.Errorf("discord /users/@me: unreadable response")
	}
	name := out.Username
	if out.Discriminator != "" && out.Discriminator != "0" {
		name += "#" + out.Discriminator
	}
	return "Connected as " + name, nil
}

// testChannelProviderToken handles the appChannelTest request when the
// caller names a provider whose adapter has a real credential check. It
// writes the HTTP response and returns true when handled; false means "no
// validator for this adapter, fall through to the webhook smoke test" so an
// unrecognized/webhook provider name doesn't change existing behavior.
func (d *Daemon) testChannelProviderToken(w http.ResponseWriter, r *http.Request, appID, provider string) bool {
	adapter, cfg, ok := d.channelProviderConfig(r.Context(), appID, provider)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "unknown channel provider")
		return true
	}
	validate, known := channelTokenValidators[strings.ToLower(adapter)]
	if !known {
		return false
	}
	// Validate THIS user's own token, not getAny's first-found (which would test
	// another user's credential and report the wrong result).
	resolved, _ := d.resolveConfigSecretsForUser(userIDOf(r.Context()), appID, cfg).(map[string]any)
	token, _ := resolved["token"].(string)
	if strings.TrimSpace(token) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "no token configured for this provider")
		return true
	}
	detail, err := validate(r.Context(), token)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return true
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "detail": detail})
	return true
}

// resolveConfigSecretsForUser resolves {{secret.X}} placeholders with THIS user's
// own secrets only (store keyed by user_id). Building a per-user trigger must never
// fall back to getAny — that returns the first row for (app,key) regardless of
// user, i.e. one user's bot token injected into another user's trigger (a
// cross-tenant leak, and the cause of getUpdates 409 when every trigger polled the
// same bot). An unset secret is left as its placeholder (the trigger is simply not
// operational until the user configures it), never resolved to someone else's.
func (d *Daemon) resolveConfigSecretsForUser(userID, appID string, v any) any {
	if userID == "" {
		return v
	}
	store := d.ensureSecretStore()
	return resolveSecretPlaceholders(v, func(key string) (string, bool) {
		return store.get(userID, appID, key)
	})
}

// channelSecretKeysForApp returns the set of {{secret.X}} keys referenced inside
// the app's channel providers' config (e.g. a Telegram/Discord bot token). These
// are owned by the channel setup step, so callers can exclude them from the
// generic required-secrets list.
func channelSecretKeysForApp(app *appmgr.RuntimeApp) map[string]bool {
	out := map[string]bool{}
	if app == nil || app.Definition == nil || app.Definition.Tools == nil {
		return out
	}
	block, ok := app.Definition.Tools.Modules["channels"]
	if !ok {
		return out
	}
	providers, _ := block.Config["providers"].(map[string]any)
	for _, raw := range providers {
		pm, _ := raw.(map[string]any)
		if pm == nil {
			continue
		}
		keys := map[string]struct{}{}
		collectSecretKeys(pm["config"], keys)
		for k := range keys {
			out[k] = true
		}
	}
	return out
}

func collectSecretKeys(v any, into map[string]struct{}) {
	switch t := v.(type) {
	case string:
		for _, m := range channelSecretRe.FindAllStringSubmatch(t, -1) {
			into[m[1]] = struct{}{}
		}
	case map[string]any:
		for _, vv := range t {
			collectSecretKeys(vv, into)
		}
	case []any:
		for _, vv := range t {
			collectSecretKeys(vv, into)
		}
	}
}
