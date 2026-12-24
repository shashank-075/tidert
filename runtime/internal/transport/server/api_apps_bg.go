package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	neturl "net/url"
	"os"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/background/userauth"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	bgchannels "github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/background/service"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/modulesettings"
)

var channelCredentialField = map[string]string{
	"telegram": "token",
	"discord":  "token",
	"whatsapp": "access_token",
	"webhook":  "signature_secret",
}

func injectChannelCredential(cfg map[string]any, adapter, value string) map[string]any {
	field, ok := channelCredentialField[adapter]
	if !ok || value == "" {
		return cfg
	}
	return withConfigField(cfg, field, value)
}

// withConfigField returns a shallow copy of cfg with one field set — never
// mutates the caller's map (the same map is shared with the app definition).
func withConfigField(cfg map[string]any, field string, value any) map[string]any {
	out := make(map[string]any, len(cfg)+1)
	for k, v := range cfg {
		out[k] = v
	}
	out[field] = value
	return out
}

// webhookRouteTokenKey is the reserved per-(user,app) secret that seeds a
// user's unique inbound webhook path. Stored in user_app_secret — the same
// durable DB table as every other per-user secret, so it survives restarts,
// reboots and redeploys. Never an env var.
const webhookRouteTokenKey = "__wh_route_token__"

// webhookInboundPath is the ONE canonical shape of a per-user inbound webhook
// path: /hook/<app_id>/<token>. Registration and the Setup display both call it,
// so they can never drift. Putting the app id in the path (instead of an
// app-author-chosen base) makes the URL self-documenting and collision-proof by
// construction — two different apps can never share a path even if their authors
// pick the same name, and a user with several webhook apps gets clearly distinct
// URLs. The token still supplies the per-user secret + identity.
func webhookInboundPath(appID, token string) string {
	return "/hook/" + appID + "/" + token
}

// ensureWebhookRouteToken returns this user's durable, unguessable webhook route
// token for an app, creating and persisting one on first use. This token is what
// makes each user's inbound URL unique (/hook/<app_id>/<token>): the URL alone
// identifies BOTH the app (path segment) and the user (token), so routing never
// has to trust a user_id carried in the request body.
func (d *Daemon) ensureWebhookRouteToken(ctx context.Context, userID, appID string) string {
	if userID == "" || appID == "" {
		return ""
	}
	store := d.ensureSecretStore()
	if v, ok := store.get(userID, appID, webhookRouteTokenKey); ok && v != "" && v != secretSentinel {
		return v
	}
	tok, err := randomSecret()
	if err != nil || tok == "" {
		return ""
	}
	store.set(userID, appID, webhookRouteTokenKey, tok)
	return tok
}

func (d *Daemon) pushTriggersToBackground(ctx context.Context, app *appmgr.App, accessToken string) {
	owner := app.OwnerUserID
	apiKey := d.ensureBackgroundAPIKey(owner, accessToken)
	refresh, _ := d.ensureSecretStore().get(owner, bgAuthApp, bgAuthKey)
	d.pushTriggersAs(ctx, app, owner, refresh, apiKey)
}

// refreshChannelPlugins has the background service open or close channel plugins now. It also looks by itself from time
// to time, so a call that fails only delays it.
func (d *Daemon) refreshChannelPlugins(ctx context.Context) {
	if d.cfg.Background.OpsURL == "" || !bgchannels.Plugins.Enabled() {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(d.cfg.Background.OpsURL, "/")+"/ops/channels/refresh", nil)
	if err != nil {
		return
	}
	if tok := d.backgroundOpsToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		d.logger.Warn("background: channel plugins not refreshed", slog.String("err", err.Error()))
		return
	}
	resp.Body.Close()
}

func (d *Daemon) pauseTriggersInBackground(ctx context.Context, appID string, paused bool) {
	if d.cfg.Background.OpsURL == "" || appID == "" {
		return
	}
	action := "resume"
	if paused {
		action = "pause"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.Background.OpsURL+"/ops/triggers/"+action+"?app="+neturl.QueryEscape(appID), nil)
	if err != nil {
		return
	}
	opsTok := strings.TrimSpace(d.cfg.Background.OpsToken)
	if opsTok == "" {
		opsTok = strings.TrimSpace(os.Getenv("TIDE_BG_OPS_TOKEN"))
	}
	if opsTok != "" {
		req.Header.Set("Authorization", "Bearer "+opsTok)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		d.logger.Warn("background: "+action+" triggers failed", slog.String("app", appID), slog.String("err", err.Error()))
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		d.logger.Warn("background: "+action+" triggers refused", slog.String("app", appID), slog.Int("status", resp.StatusCode))
	}
}

func (d *Daemon) purgeTriggersFromBackground(ctx context.Context, appID string) {
	if d.cfg.Background.OpsURL == "" || appID == "" {
		return
	}
	d.refreshChannelPlugins(ctx)
	url := d.cfg.Background.OpsURL + "/ops/triggers?app=" + neturl.QueryEscape(appID)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return
	}
	opsTok := strings.TrimSpace(d.cfg.Background.OpsToken)
	if opsTok == "" {
		opsTok = strings.TrimSpace(os.Getenv("TIDE_BG_OPS_TOKEN"))
	}
	if opsTok != "" {
		req.Header.Set("Authorization", "Bearer "+opsTok)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		d.logger.Warn("background: purge triggers failed", slog.String("app", appID), slog.String("err", err.Error()))
		return
	}
	resp.Body.Close()
	d.logger.Info("background: triggers purged", slog.String("app", appID), slog.Int("status", resp.StatusCode))
}

// persistPerUserSchedule stores a cron trigger's schedule (+ optional timezone)
// into the user's per-user "channels" module settings, so pushTriggersAs carries
// it forward on every re-push. Without this the custom schedule lives ONLY in the
// live ops trigger row; any re-provision (opening the Channels view, saving a
// secret) rebuilds the trigger from manifest ⊕ module settings and silently
// resets the schedule to the manifest default — the "I don't see my schedule /
// I have to set it twice" bug. Read-merge-write: Set replaces the whole module
// blob, so we DeepMerge onto the existing deltas and never drop the user's other
// channels settings.
func (d *Daemon) persistPerUserSchedule(ctx context.Context, userID, appID, provider, schedule, timezone string) {
	if d.moduleSettings == nil || userID == "" || appID == "" || provider == "" || schedule == "" {
		return
	}
	cfg := map[string]any{"schedule": schedule}
	if timezone != "" {
		cfg["timezone"] = timezone
	}
	delta := map[string]any{
		"providers": map[string]any{
			provider: map[string]any{"config": cfg},
		},
	}
	merged := modulesettings.DeepMerge(d.moduleSettings.Deltas(ctx, userID, appID, "channels"), delta)
	if err := d.moduleSettings.Set(ctx, userID, appID, "channels", merged); err != nil {
		d.logger.Warn("background: persist per-user schedule failed (non-fatal)",
			slog.String("app", appID), slog.String("provider", provider), slog.String("err", err.Error()))
	}
}

func (d *Daemon) pushTriggersAs(ctx context.Context, app *appmgr.App, owner, refreshToken, apiKey string) {
	if d.cfg.Background.OpsURL == "" {
		return
	}
	d.refreshChannelPlugins(ctx)
	def, err := d.appMgr.GetManifest(ctx, app.AppID)
	if err != nil || def == nil || def.Tools == nil {
		return
	}
	chMod, ok := def.Tools.Modules["channels"]
	if !ok {
		return
	}
	// Overlay THIS user's per-user module settings on the manifest channels config
	// so each user's trigger carries their OWN configuration (e.g. their own cron
	// schedule) — two users of the same app run different configs with no collision,
	// since each gets a distinct per-user trigger built from the merged config.
	moduleCfg := chMod.Config
	if d.moduleSettings != nil && owner != "" {
		if deltas := d.moduleSettings.Deltas(ctx, owner, app.AppID, "channels"); len(deltas) > 0 {
			moduleCfg = modulesettings.DeepMerge(chMod.Config, deltas)
		}
	}
	cfgRaw, ok := moduleCfg["providers"]
	if !ok {
		return
	}
	b, err := json.Marshal(map[string]any{"providers": cfgRaw})
	if err != nil {
		return
	}
	var chanCfg bgchannels.ModuleConfig
	if err := json.Unmarshal(b, &chanCfg); err != nil {
		return
	}
	chanCfg.Normalize()

	if apiKey != "" {
		refreshToken = ""
	} else if refreshToken != "" {
		refreshToken = d.backgroundSessionToken(ctx, owner, refreshToken)
	}

	testOnly := app.Visibility == appmgr.VisibilityDebug

	base := d.cfg.Background.OpsURL
	client := &http.Client{Timeout: 10 * time.Second}
	opsTok := strings.TrimSpace(d.cfg.Background.OpsToken)
	if opsTok == "" {
		// Same secret the managed BG process reads (TIDE_BG_OPS_TOKEN).
		opsTok = strings.TrimSpace(os.Getenv("TIDE_BG_OPS_TOKEN"))
	}

	for name, pc := range chanCfg.Providers {
		if pc.Channel != "" {
			// The background service opens channel plugins itself, from the installed app.
			if !bgchannels.Plugins.Enabled() {
				d.logger.Warn("background: provider not opened, features.channel_plugins is off", slog.String("app", app.AppID), slog.String("provider", name))
			}
			continue
		}
		if !pc.IsEnabled() {
			continue
		}
		act := pc.Activation
		if act.Session == "" {
			act.Session = bgchannels.SessionPerEvent
		}
		if act.Reply == "" {
			act.Reply = bgchannels.ReplyNone
		}
		// Per-user resolution: this user's OWN token/secrets only — never getAny,
		// which would inject another user's credential into this user's trigger.
		resolvedConfig, _ := d.resolveConfigSecretsForUser(owner, app.AppID, pc.Config).(map[string]any)
		if resolvedConfig == nil {
			resolvedConfig = pc.Config
		}
		schedule, _ := resolvedConfig["schedule"].(string)
		if tz, _ := resolvedConfig["timezone"].(string); strings.TrimSpace(tz) == "" && strings.TrimSpace(schedule) != "" {
			if own := d.userTimezone(ctx, owner); own != "" {
				withTZ := make(map[string]any, len(resolvedConfig)+1)
				for k, v := range resolvedConfig {
					withTZ[k] = v
				}
				withTZ["timezone"] = own
				resolvedConfig = withTZ
			}
		}

		boundUserID := owner
		if pc.Credential.Scope == schema.CredScopePerAppShared {
			if app.PublisherUserID != "" {
				boundUserID = app.PublisherUserID
			}
			if provider := firstNonEmptyStr(pc.Credential.Provider, pc.Adapter); provider != "" && d.credResolver != nil {
				if apiKeyVal, _, ok := d.credResolver.Lookup(ctx, boundUserID, provider); ok {
					resolvedConfig = injectChannelCredential(resolvedConfig, pc.Adapter, apiKeyVal)
				}
			}
		}

		// Webhook primitive: give this user a UNIQUE inbound path (…/<base>/<token>)
		// so the URL alone identifies both the app and the user. This is a channel
		// primitive — every app declaring `adapter: webhook` gets it for free, with
		// no app-specific config. Two consequences that fix the shared-URL design:
		//   • Routing to the user no longer trusts a user_id in the request body —
		//     the secret token in the path IS the identity. We pin the activation
		//     owner to this trigger's bound user, overriding any payload template.
		//   • Each user gets their own copy-paste URL, isolated from everyone else.
		if pc.Adapter == "webhook" && boundUserID != "" {
			if token := d.ensureWebhookRouteToken(ctx, boundUserID, app.AppID); token != "" {
				resolvedConfig = withConfigField(resolvedConfig, "inbound_path", webhookInboundPath(app.AppID, token))
				act.Owner = boundUserID
			}
		}

		req := service.CreateTriggerRequest{
			AppID:        app.AppID,
			Provider:     name,
			Adapter:      pc.Adapter,
			Schedule:     schedule,
			Config:       resolvedConfig,
			Activation:   &act,
			Owner:        owner,
			RefreshToken: refreshToken,
			APIKey:       apiKey,
			TestOnly:     testOnly,
			BoundUserID:  boundUserID,
		}
		body, err := json.Marshal(req)
		if err != nil {
			continue
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/ops/triggers", bytes.NewReader(body))
		if err != nil {
			continue
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if opsTok != "" {
			httpReq.Header.Set("Authorization", "Bearer "+opsTok)
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			d.logger.Warn("background: push trigger failed", slog.String("app", app.AppID), slog.String("provider", name), slog.String("err", err.Error()))
			continue
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			d.logger.Warn("background: push trigger rejected",
				slog.String("app", app.AppID),
				slog.String("provider", name),
				slog.Int("status", resp.StatusCode),
				slog.String("body", strings.TrimSpace(string(bodyBytes))))
			continue
		}
		d.logger.Info("background: trigger pushed", slog.String("app", app.AppID), slog.String("provider", name), slog.String("adapter", pc.Adapter))
	}
}

func (d *Daemon) backgroundSessionToken(ctx context.Context, owner, refreshToken string) string {
	base := d.authBaseURL()
	if base == "" {
		return ""
	}
	res, err := userauth.NewClient(base).Fork(ctx, refreshToken, "tide-background")
	if err != nil {
		d.gwJWTWarn("background: no session of its own for this owner, its triggers wait for the next sign-in", "user_id", owner, "err", err.Error())
		return ""
	}
	return res.RefreshToken
}
