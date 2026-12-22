package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/tidert/tidert/runtime/internal/transport/serviceauth"

	kservice "github.com/kardianos/service"

	"github.com/tidert/tidert/runtime/internal/application/background/adapter/connector"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/cron"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/discord"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/rss"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/telegram"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/webhook"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/whatsapp"
	"github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/background/daemonclient"
	"github.com/tidert/tidert/runtime/internal/application/background/discovery"
	"github.com/tidert/tidert/runtime/internal/application/background/processor"
	"github.com/tidert/tidert/runtime/internal/application/background/service"
	"github.com/tidert/tidert/runtime/internal/application/background/store"
	"github.com/tidert/tidert/runtime/internal/application/background/userauth"
	"github.com/tidert/tidert/runtime/internal/platform/singleton"
)

type inbound struct{ mgr *processor.Manager }

func (i *inbound) Handler() http.Handler           { return i.mgr.Handler() }
func (i *inbound) Start(ctx context.Context) error { return i.mgr.Start(ctx) }

var channelRuntimeAdapters = map[string]bool{
	"discord": true, "telegram": true, "rss": true, "whatsapp": true,
}

func loadDisabledProviders(ctx context.Context, st *store.Store) (map[string]bool, error) {
	triggers, err := st.AllTriggers(ctx, "", false)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool)
	for _, t := range triggers {
		if !t.Enabled {
			out[t.AppID+"\x00"+t.Provider] = true
		}
	}
	return out, nil
}

func loadDisabledWebhookNames(ctx context.Context, st *store.Store) (map[string]bool, error) {
	triggers, err := st.AllTriggers(ctx, "", false)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool)
	for _, t := range triggers {
		if t.Adapter == "webhook" && !t.Enabled {
			out[t.Provider] = true
		}
	}
	return out, nil
}

func filterDisabled[T any](in []T, disabled map[string]bool, key func(T) string) []T {
	if len(disabled) == 0 {
		return in
	}
	out := make([]T, 0, len(in))
	for _, p := range in {
		if !disabled[key(p)] {
			out = append(out, p)
		}
	}
	return out
}

func loadWebhooksFromDB(ctx context.Context, st *store.Store) ([]webhook.Provider, error) {
	triggers, err := st.AllTriggers(ctx, "", true)
	if err != nil {
		return nil, err
	}
	var out []webhook.Provider
	for _, t := range triggers {
		if t.Adapter != "webhook" || t.ConfigJSON == "" {
			continue
		}
		var spec processor.TriggerSpec
		if err := json.Unmarshal([]byte(t.ConfigJSON), &spec); err != nil || len(spec.Config) == 0 {
			continue
		}
		p := discovery.WebhookProviderFromConfig(t.Provider, spec.Config)
		if p.Path == "" {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func mergeWebhookProviders(yaml, db []webhook.Provider) []webhook.Provider {
	byPath := make(map[string]webhook.Provider, len(yaml)+len(db))
	order := make([]string, 0, len(yaml)+len(db))
	for _, p := range append(append([]webhook.Provider{}, yaml...), db...) {
		if p.Path == "" {
			continue
		}
		if _, seen := byPath[p.Path]; !seen {
			order = append(order, p.Path)
		}
		byPath[p.Path] = p
	}
	out := make([]webhook.Provider, 0, len(order))
	for _, path := range order {
		out = append(out, byPath[path])
	}
	return out
}

func rearmFunc(client *daemonclient.Client, st *store.Store, mgr *processor.Manager, ca *cron.Adapter, cona *connector.Adapter, wa *webhook.Adapter, ra *rss.Adapter, ta *telegram.Adapter, wsa *whatsapp.Adapter, da *discord.Adapter, umgr *userauth.Manager) func(context.Context, service.CreateTriggerRequest) (store.Trigger, error) {
	return func(ctx context.Context, req service.CreateTriggerRequest) (store.Trigger, error) {
		if umgr != nil && req.Owner != "" {
			if req.APIKey != "" {
				_ = umgr.SaveAPIKey(ctx, req.Owner, req.APIKey)
			} else if req.RefreshToken != "" {
				_ = umgr.Save(ctx, req.Owner, req.RefreshToken)
			}
		}
		activation := channels.ActivationConfig{
			Agent:       req.Agent,
			Message:     req.Message,
			Owner:       req.Owner,
			Context:     req.Context,
			Session:     orDefault(req.Session, channels.SessionPerEvent),
			Reply:       orDefault(req.Reply, channels.ReplyAuto),
			Reports:     req.Reports,
			Attachments: req.Attachments,
		}
		if req.Activation != nil {
			activation = *req.Activation
		}
		if req.Owner != "" {
			activation.Owner = req.Owner
		}
		if req.Kind == "schedule" {
			activation.ExactSession = true
		}

		spec := processor.TriggerSpec{
			AppID: req.AppID, Provider: req.Provider, Adapter: req.Adapter,
			DefaultAgent: req.Agent, Schedule: req.Schedule,
			Activation: activation, Config: req.Config,
			BoundUserID: req.BoundUserID, CredentialID: req.CredentialID,
		}

		// A redeploy/autosave re-pushes every trigger the app YAML declares,
		// whether or not the user paused one from the UI. mgr.Arm below
		// already preserves an existing Enabled=false row (see
		// processor.Manager.arm) - this mirrors that same check here so the
		// LIVE adapter (the actual ticker/listener goroutine) isn't
		// restarted for a trigger that must stay paused.
		wasPaused := false
		if prev, perr := st.GetTrigger(ctx, processor.TriggerIDForUser(req.AppID, req.Provider, req.BoundUserID)); perr == nil {
			wasPaused = !prev.Enabled
		}

		switch req.Adapter {
		case "webhook":
			if wa == nil {
				return store.Trigger{}, fmt.Errorf("webhook adapter not initialized")
			}
			// TestOnly arms exactly like production - real cron tick, real
			// webhook route - it's only a DB label for the UI's debug badge.
			// An "Install for Test" app that doesn't run for real proves
			// nothing about whether it'll work once published.
			if !wasPaused {
				p := discovery.WebhookProviderFromConfig(req.Provider, req.Config)
				if err := wa.Arm(p); err != nil {
					return store.Trigger{}, err
				}
			}
			armFn := mgr.Arm
			if req.TestOnly {
				armFn = mgr.ArmTestOnly
			}
			id, err := armFn(ctx, spec)
			if err != nil {
				return store.Trigger{}, err
			}
			return st.GetTrigger(ctx, id)

		case "cron":
			// Timezone (IANA, e.g. "Europe/Paris") lives in the provider config so a
			// user's "every day at 08:00" fires at 08:00 THEIR time. Empty = UTC.
			tz, _ := req.Config["timezone"].(string)
			sched, err := cron.ParseIn(req.Schedule, tz)
			if err != nil {
				return store.Trigger{}, fmt.Errorf("invalid cron schedule %q (tz %q): %w", req.Schedule, tz, err)
			}
			arm := mgr.Arm
			if req.Kind == "schedule" {
				arm = mgr.ArmSchedule
			}
			if req.TestOnly {
				arm = mgr.ArmTestOnly
			}
			id, err := arm(ctx, spec)
			if err != nil {
				return store.Trigger{}, err
			}
			// A cron runs agent turns on a schedule. It must NEVER tick ownerless —
			// that would fire under the service identity with nobody having armed it
			// (a builtin declaring cron would silently run forever). The trigger row
			// + route are stored (dormant); the ticker arms ONLY when bound to a
			// user, and then under that user's per-user key (like a channel).
			if !wasPaused && req.BoundUserID != "" {
				var catchUp time.Time
				if runs, rerr := st.ListRuns(ctx, store.RunFilter{TriggerID: id, Limit: 1}); rerr == nil && len(runs) == 1 {
					catchUp = runs[0].StartedAt
				}
				ca.Arm(cron.Provider{
					AppID:       req.AppID,
					Name:        processor.ChannelProviderName(req.Provider, req.BoundUserID),
					Schedule:    sched,
					CatchUpFrom: catchUp,
				})
			}
			return st.GetTrigger(ctx, id)

		case "connector":
			if cona == nil {
				return store.Trigger{}, fmt.Errorf("connector adapter not initialized")
			}
			armFn := mgr.Arm
			if req.TestOnly {
				armFn = mgr.ArmTestOnly
			}
			id, err := armFn(ctx, spec)
			if err != nil {
				return store.Trigger{}, err
			}
			// Like cron: never arm ownerless — the Hub resolves the per-user
			// token and cursor by user id, so a trigger with no bound user could not
			// poll. Dormant until bound; then it polls under THAT user.
			if !wasPaused && req.BoundUserID != "" {
				cona.Arm(connectorProviderFromReq(req))
			}
			return st.GetTrigger(ctx, id)

		default:
			if channelRuntimeAdapters[req.Adapter] {
				armFn := mgr.Arm
				if req.TestOnly {
					armFn = mgr.ArmTestOnly
				}
				id, err := armFn(ctx, spec)
				if err != nil {
					return store.Trigger{}, err
				}
				switch req.Adapter {
				case "rss":
					if ra == nil {
						return store.Trigger{}, fmt.Errorf("rss adapter not initialized")
					}
					// Like cron, an rss poll runs agent turns — never arm it ownerless.
					// Dormant until bound to a user; then armed under that user's key.
					if !wasPaused && req.BoundUserID != "" {
						pn := processor.ChannelProviderName(req.Provider, req.BoundUserID)
						rp := discovery.RSSProviderFromConfig(req.AppID, pn, req.Config)
						rp.CursorKey = id
						if err := ra.Arm(rp); err != nil {
							return store.Trigger{}, err
						}
					}
				case "telegram":
					if ta == nil {
						return store.Trigger{}, fmt.Errorf("telegram adapter not initialized")
					}
					// Never arm a channel with no bound user: its per-user credential
					// ({{secret.token}}) is unresolved, so it would just poll a bad
					// token forever. Dormant until a user connects their own bot.
					if !wasPaused && req.BoundUserID != "" {
						pn := processor.ChannelProviderName(req.Provider, req.BoundUserID)
						tp := discovery.TelegramProviderFromConfig(req.AppID, pn, req.Config)
						tp.CursorKey = id // the actual trigger row id — the cursor is stored on it
						if err := ta.Arm(tp); err != nil {
							return store.Trigger{}, err
						}
					}
				case "whatsapp":
					if wsa == nil {
						return store.Trigger{}, fmt.Errorf("whatsapp adapter not initialized")
					}
					if !wasPaused {
						if err := wsa.Arm(discovery.WhatsAppProviderFromConfig(req.AppID, req.Provider, req.Config)); err != nil {
							return store.Trigger{}, err
						}
					}
				case "discord":
					if da == nil {
						return store.Trigger{}, fmt.Errorf("discord adapter not initialized")
					}
					if !wasPaused && req.BoundUserID != "" {
						pn := processor.ChannelProviderName(req.Provider, req.BoundUserID)
						if err := da.Arm(discovery.DiscordProviderFromConfig(req.AppID, pn, req.Config)); err != nil {
							return store.Trigger{}, err
						}
					}
				}
				return st.GetTrigger(ctx, id)
			}
			return store.Trigger{}, fmt.Errorf("adapter %q cannot be armed at runtime (supported: cron, connector, channels)", req.Adapter)
		}
	}
}

// disarmFunc returns whether a LIVE adapter goroutine was actually cancelled
// (bool), so the ops response's "disarmed" reflects reality instead of always
// reporting true. false means nothing was armed on THIS instance for that
// trigger (e.g. it's armed on a different daemon instance) — a real signal, not
// an error, so err stays nil.
func disarmFunc(ca *cron.Adapter, ra *rss.Adapter, ta *telegram.Adapter, da *discord.Adapter, wsa *whatsapp.Adapter, wa *webhook.Adapter, cona *connector.Adapter) func(context.Context, store.Trigger) (bool, error) {
	return func(_ context.Context, t store.Trigger) (bool, error) {
		switch t.Adapter {
		case "cron":
			return ca.Disarm(processor.ChannelProviderName(t.Provider, t.BoundUserID)), nil
		case "connector":
			if cona != nil {
				return cona.Disarm(processor.ChannelProviderName(t.Provider, t.BoundUserID)), nil
			}
		case "rss":
			if ra != nil {
				return ra.Disarm(processor.ChannelProviderName(t.Provider, t.BoundUserID)), nil
			}
		case "telegram":
			if ta != nil {
				return ta.Disarm(processor.ChannelProviderName(t.Provider, t.BoundUserID)), nil
			}
		case "discord":
			if da != nil {
				return da.Disarm(processor.ChannelProviderName(t.Provider, t.BoundUserID)), nil
			}
		case "whatsapp":
			if wsa != nil {
				return wsa.Disarm(t.Provider), nil
			}
		case "webhook":
			if wa != nil {
				return wa.Disarm(t.Provider), nil
			}
		}
		return false, nil
	}
}

// connectorProviderFromReq builds a live connector provider from an arm request.
// No auth/cursor here — the Hub owns both, resolved by (user, app, trigger).
func connectorProviderFromReq(req service.CreateTriggerRequest) connector.Provider {
	conn, _ := req.Config["connector"].(string)
	trig, _ := req.Config["trigger"].(string)
	interval := 60 * time.Second
	if sec, ok := req.Config["interval"].(float64); ok && sec > 0 {
		interval = time.Duration(sec) * time.Second
	}
	return connector.Provider{
		AppID:     req.AppID,
		Name:      processor.ChannelProviderName(req.Provider, req.BoundUserID),
		UserID:    req.BoundUserID,
		Connector: conn,
		Trigger:   trig,
		Interval:  interval,
	}
}

// loadConnectorsFromDB re-arms per-user connector triggers persisted in the DB.
func loadConnectorsFromDB(ctx context.Context, st *store.Store) ([]connector.Provider, error) {
	triggers, err := st.AllTriggers(ctx, "", true)
	if err != nil {
		return nil, err
	}
	var out []connector.Provider
	for _, t := range triggers {
		if t.Adapter != "connector" || t.BoundUserID == "" || t.ConfigJSON == "" {
			continue
		}
		var cfg map[string]any
		if err := json.Unmarshal([]byte(t.ConfigJSON), &cfg); err != nil {
			continue
		}
		conn, _ := cfg["connector"].(string)
		trig, _ := cfg["trigger"].(string)
		if conn == "" || trig == "" {
			continue
		}
		interval := 60 * time.Second
		if sec, ok := cfg["interval"].(float64); ok && sec > 0 {
			interval = time.Duration(sec) * time.Second
		}
		out = append(out, connector.Provider{
			AppID:     t.AppID,
			Name:      processor.ChannelProviderName(t.Provider, t.BoundUserID),
			UserID:    t.BoundUserID,
			Connector: conn,
			Trigger:   trig,
			Interval:  interval,
		})
	}
	return out, nil
}

func loadChannelsFromDB(ctx context.Context, st *store.Store) (rssP []rss.Provider, tgP []telegram.Provider, waP []whatsapp.Provider, dcP []discord.Provider, err error) {
	triggers, err := st.AllTriggers(ctx, "", true)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	for _, t := range triggers {
		if t.ConfigJSON == "" {
			continue
		}
		var spec processor.TriggerSpec
		if json.Unmarshal([]byte(t.ConfigJSON), &spec) != nil || len(spec.Config) == 0 {
			continue
		}
		switch t.Adapter {
		case "rss":
			// rss runs agent turns — re-arm only per-user (bound) feeds, never ownerless.
			if t.BoundUserID == "" {
				continue
			}
			pn := processor.ChannelProviderName(t.Provider, t.BoundUserID)
			rp := discovery.RSSProviderFromConfig(t.AppID, pn, spec.Config)
			rp.CursorKey = t.ID // cursor is stored on the trigger row, keyed by its id
			rssP = append(rssP, rp)
		case "telegram":
			// Never re-arm a channel with no bound user (unresolved per-user token).
			if t.BoundUserID == "" {
				continue
			}
			pn := processor.ChannelProviderName(t.Provider, t.BoundUserID)
			tp := discovery.TelegramProviderFromConfig(t.AppID, pn, spec.Config)
			tp.CursorKey = t.ID
			tgP = append(tgP, tp)
		case "whatsapp":
			waP = append(waP, discovery.WhatsAppProviderFromConfig(t.AppID, t.Provider, spec.Config))
		case "discord":
			if t.BoundUserID == "" {
				continue
			}
			pn := processor.ChannelProviderName(t.Provider, t.BoundUserID)
			dcP = append(dcP, discovery.DiscordProviderFromConfig(t.AppID, pn, spec.Config))
		}
	}
	return rssP, tgP, waP, dcP, nil
}

// loadCronsFromDB re-arms ONLY per-user (bound) cron triggers at boot. A cron
// runs agent turns on a schedule, so an ownerless one must never tick — manifest
// crons stay dormant until a user arms one for their account. Each armed cron is
// keyed per-user (ChannelProviderName), matching the runtime arm and its route.
func healUnboundSchedules(ctx context.Context, st *store.Store) (int, error) {
	triggers, err := st.AllTriggers(ctx, "", false)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range triggers {
		if t.Kind != "schedule" || t.Adapter != "cron" || t.ConfigJSON == "" {
			continue
		}
		var cfg map[string]any
		if json.Unmarshal([]byte(t.ConfigJSON), &cfg) != nil {
			continue
		}
		act, _ := cfg["activation"].(map[string]any)
		if act == nil {
			continue
		}
		owner, _ := act["Owner"].(string)
		exact, _ := act["ExactSession"].(bool)
		upd := map[string]any{}
		if t.BoundUserID == "" && owner != "" {
			upd["bound_user_id"] = owner
		}
		if !exact {
			act["ExactSession"] = true
			raw, merr := json.Marshal(cfg)
			if merr != nil {
				continue
			}
			upd["config_json"] = string(raw)
		}
		if len(upd) == 0 || (t.BoundUserID == "" && owner == "") {
			continue
		}
		if err := st.DB().WithContext(ctx).Model(&store.Trigger{}).Where("id = ?", t.ID).Updates(upd).Error; err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func loadCronsFromDB(ctx context.Context, st *store.Store) ([]cron.Provider, error) {
	triggers, err := st.AllTriggers(ctx, "", true)
	if err != nil {
		return nil, err
	}
	var out []cron.Provider
	for _, t := range triggers {
		if t.Adapter != "cron" || t.BoundUserID == "" || t.ConfigJSON == "" {
			continue
		}
		var spec processor.TriggerSpec
		if json.Unmarshal([]byte(t.ConfigJSON), &spec) != nil || spec.Schedule == "" {
			continue
		}
		tz, _ := spec.Config["timezone"].(string)
		sched, perr := cron.ParseIn(spec.Schedule, tz)
		if perr != nil {
			continue
		}
		out = append(out, cron.Provider{
			AppID:    t.AppID,
			Name:     processor.ChannelProviderName(t.Provider, t.BoundUserID),
			Schedule: sched,
		})
	}
	return out, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func daemonStateDir() string {
	if dir := os.Getenv("TIDE_DATA_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".tide")
}

func runBackground(ctx context.Context) error {
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	if os.Getenv("TIDE_BG_DAEMON_URL") == "" {
		if dir := daemonStateDir(); dir != "" {
			if port, ok := singleton.ReadPortFile(dir); ok {
				_ = os.Setenv("TIDE_BG_DAEMON_URL", fmt.Sprintf("http://127.0.0.1:%d", port))
			}
		}
	}

	cfg := service.FromEnv()
	svcTokens := serviceauth.FromEnv(cfg.AuthURL, "TIDE_BG_SERVICE_JWT")
	client := daemonclient.New(cfg.DaemonURL, cfg.ServiceJWT, daemonclient.WithOpsToken(cfg.OpsToken), daemonclient.WithServiceToken(svcTokens.Token))
	startTok := svcTokens.Token(context.Background())

	switch {
	case svcTokens.UsesKey() && startTok == "":
		log.Warn("background: the service key (TIDE_SERVICE_KEY) was not exchanged for a token yet; retrying on every call")
	case startTok == "":
		log.Info("background: no service JWT (TIDE_BG_SERVICE_JWT) set — OK only if the daemon runs with auth disabled (dev); in production, waking user-owned sessions requires a service token")
	case !daemonclient.CanImpersonate(startTok):
		log.Warn("background: service JWT lacks the impersonation grant — wakes of user-owned sessions will be rejected (403). Use a dedicated SERVICE token (role \"service\" or permission \"sessions:impersonate\"), not a plain user token")
	}

	build := func(st *store.Store) (service.Setup, error) {
		ca := cron.New(nil)

		ustore := userauth.NewStore(st.DB())
		if merr := ustore.Migrate(); merr != nil {
			log.Warn("background: user-token store migrate failed", "err", merr.Error())
		}
		umgr := userauth.NewManager(ustore, userauth.NewClient(cfg.AuthURL))
		client.SetUserTokenProvider(umgr.Token)
		go func() {
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if n, serr := umgr.SeparateSessions(sctx, "tide-background"); serr != nil {
				log.Warn("background: sessions not separated from the daemon's", "err", serr.Error())
			} else if n > 0 {
				log.Info("background: sessions of its own opened", "count", n)
			}
		}()

		reg := discovery.NewBaseRegistry(ca)

		// Connector Hub trigger adapter: stateless (the Hub owns the cursor), so it
		// registers unconditionally and per-user triggers arm into it from the DB.
		cona := connector.New(os.Getenv("TIDE_CONNECTORS_URL"), os.Getenv("TIDE_CONNECTORS_SECRET"), nil, log)
		reg.Register(cona)

		var channelPlan discovery.Plan
		if apps, serr := discovery.ScanApps(cfg.AppsDir); serr != nil {
			log.Warn("background: apps dir unreadable, no channels armed from disk", "dir", cfg.AppsDir, "err", serr.Error())
		} else {
			secretFn := func(appID, key string) string {
				v, _ := client.AppChannelSecret(context.Background(), appID, key)
				return v
			}
			channelPlan = discovery.BuildPlan(apps, os.Getenv, secretFn)
		}

		disabled, derr := loadDisabledProviders(context.Background(), st)
		if derr != nil {
			log.Warn("background: could not load paused triggers from DB; a paused trigger may come back live this boot", "err", derr.Error())
		}
		disabledWebhooks, dwerr := loadDisabledWebhookNames(context.Background(), st)
		if dwerr != nil {
			log.Warn("background: could not load paused webhook triggers from DB", "err", dwerr.Error())
		}
		channelKey := func(appID, name string) string { return appID + "\x00" + name }
		channelPlan.Feeds = filterDisabled(channelPlan.Feeds, disabled, func(p rss.Provider) string { return channelKey(p.AppID, p.Name) })
		channelPlan.Telegrams = filterDisabled(channelPlan.Telegrams, disabled, func(p telegram.Provider) string { return channelKey(p.AppID, p.Name) })
		channelPlan.WhatsApps = filterDisabled(channelPlan.WhatsApps, disabled, func(p whatsapp.Provider) string { return channelKey(p.AppID, p.Name) })
		channelPlan.Discords = filterDisabled(channelPlan.Discords, disabled, func(p discord.Provider) string { return channelKey(p.AppID, p.Name) })
		channelPlan.Crons = filterDisabled(channelPlan.Crons, disabled, func(p cron.Provider) string { return channelKey(p.AppID, p.Name) })
		channelPlan.Webhooks = filterDisabled(channelPlan.Webhooks, disabledWebhooks, func(p webhook.Provider) string { return p.Name })

		ra, ta, wsa, da := discovery.RegisterChannelAdapters(reg, channelPlan, st, log)

		// Manifest crons are ownerless and MUST stay dormant — a cron runs agent
		// turns, so it may only tick once a user has armed it for their account.
		// Re-arm ONLY the per-user (bound) crons persisted in the DB.
		if n, herr := healUnboundSchedules(context.Background(), st); herr != nil {
			log.Warn("background: could not bind older schedules to their owner", "err", herr.Error())
		} else if n > 0 {
			log.Info("background: bound older schedules to their owner", "count", n)
		}
		if cronsDB, cerr := loadCronsFromDB(context.Background(), st); cerr != nil {
			log.Warn("background: could not load cron triggers from DB", "err", cerr.Error())
		} else {
			for _, p := range cronsDB {
				ca.Arm(p)
			}
		}

		dbHooks, werr := loadWebhooksFromDB(context.Background(), st)
		if werr != nil {
			log.Warn("background: could not load webhook triggers from DB", "err", werr.Error())
		}
		wa := webhook.New(mergeWebhookProviders(channelPlan.Webhooks, dbHooks))
		reg.Register(wa)

		rssDB, tgDB, waDB, dcDB, cerr := loadChannelsFromDB(context.Background(), st)
		if cerr != nil {
			log.Warn("background: could not load channel triggers from DB", "err", cerr.Error())
		}
		for _, p := range rssDB {
			if err := ra.Arm(p); err != nil {
				log.Warn("background: re-arm rss from DB failed", "provider", p.Name, "err", err.Error())
			}
		}
		for _, p := range tgDB {
			if err := ta.Arm(p); err != nil {
				log.Warn("background: re-arm telegram from DB failed", "provider", p.Name, "err", err.Error())
			}
		}
		for _, p := range waDB {
			if err := wsa.Arm(p); err != nil {
				log.Warn("background: re-arm whatsapp from DB failed", "provider", p.Name, "err", err.Error())
			}
		}
		for _, p := range dcDB {
			if err := da.Arm(p); err != nil {
				log.Warn("background: re-arm discord from DB failed", "provider", p.Name, "err", err.Error())
			}
		}

		// Re-arm per-user connector triggers persisted in the DB (dormant at boot
		// until bound to a user, like cron).
		if connDB, cerr := loadConnectorsFromDB(context.Background(), st); cerr != nil {
			log.Warn("background: could not load connector triggers from DB", "err", cerr.Error())
		} else {
			for _, p := range connDB {
				cona.Arm(p)
			}
		}

		mgr, err := discovery.ArmFromDB(context.Background(), st, reg, log)
		if err != nil {
			return service.Setup{}, err
		}

		for _, tr := range discovery.ChannelTriggers(channelPlan) {
			if _, aerr := mgr.Arm(context.Background(), tr); aerr != nil {
				log.Warn("background: arm channel trigger failed", "provider", tr.Provider, "adapter", tr.Adapter, "err", aerr.Error())
			}
		}

		proc := processor.New(st, client, reg, nil, log)
		disarm := disarmFunc(ca, ra, ta, da, wsa, wa, cona)
		stopTrigger := func(ctx context.Context, t store.Trigger) {
			if _, err := disarm(ctx, t); err != nil {
				log.Warn("background: disarm failed", "trigger", t.ID, "err", err.Error())
			}
			if _, err := st.SetTriggerEnabled(ctx, t.ID, false); err != nil {
				log.Warn("background: disable failed", "trigger", t.ID, "err", err.Error())
			}
		}
		proc.SetAutoPause(cfg.PauseAfterFailures, func(ctx context.Context, id string, failures int, reason string) {
			t, err := st.GetTrigger(ctx, id)
			if err != nil || !t.Enabled {
				return
			}
			stopTrigger(ctx, t)
			log.Warn("background: trigger paused after repeated failures", "trigger", t.ID, "app", t.AppID, "failures", failures)
			_ = client.NotifyRun(ctx, daemonclient.RunNotice{
				UserID: t.BoundUserID, AppID: t.AppID, TriggerID: t.ID, Provider: t.Provider,
				Adapter: t.Adapter, Outcome: "paused", Error: reason, Attempt: failures,
			})
		})
		if cfg.TestTriggerTTL > 0 {
			go expireTestTriggers(ctx, st, cfg.TestTriggerTTL, stopTrigger, log)
		}
		plugins, perr := channelPlugins(cfg, st.DB(), client, log)
		if perr != nil {
			return service.Setup{}, perr
		}
		return service.Setup{
			Channels:  plugins,
			Processor: proc,
			Inbound:   &inbound{mgr: mgr},
			Rearm:     rearmFunc(client, st, mgr, ca, cona, wa, ra, ta, wsa, da, umgr),
			Disarm:    disarm,
		}, nil
	}

	svc, err := service.New(cfg, build, log)
	if err != nil {
		return fmt.Errorf("background: init failed: %w", err)
	}
	return svc.Run(ctx)
}

type program struct {
	logger kservice.Logger
	cancel context.CancelFunc
	done   chan struct{}
}

func (p *program) Start(kservice.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan struct{})
	go func() {
		defer close(p.done)
		if err := runBackground(ctx); err != nil && ctx.Err() == nil {
			_ = p.logger.Errorf("background stopped with error: %v", err)
		}
	}()
	return nil
}

func (p *program) Stop(kservice.Service) error {
	if p.cancel != nil {
		p.cancel()
	}
	if p.done != nil {
		<-p.done
	}
	return nil
}

func main() {
	dataDir := flag.String("data", "", "Data directory to serve (defaults to ~/.tide)")
	flag.Parse()
	action := flag.Arg(0)

	if *dataDir != "" {
		_ = os.Setenv("TIDE_DATA_DIR", *dataDir)
	}

	svcConfig := &kservice.Config{
		Name:             "tide-background",
		DisplayName:      "TideRT Background Service",
		Description:      "TideRT webhook and schedule trigger runner.",
		WorkingDirectory: daemonStateDir(),
		Option: kservice.KeyValue{
			"Restart":     "on-failure",
			"OnFailure":   "restart",
			"RunAtLoad":   true,
			"UserService": os.Geteuid() != 0,
		},
	}
	if *dataDir != "" {
		svcConfig.EnvVars = map[string]string{"TIDE_DATA_DIR": *dataDir}
	}

	prg := &program{}
	s, err := kservice.New(prg, svcConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service init: %v\n", err)
		os.Exit(1)
	}
	prg.logger, err = s.Logger(nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service logger: %v\n", err)
		os.Exit(1)
	}

	switch action {
	case "", "run":
		if err := s.Run(); err != nil {
			_ = prg.logger.Error(err)
			os.Exit(1)
		}
	case "status":
		st, err := s.Status()
		if err != nil {
			fmt.Fprintf(os.Stderr, "status: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("tide-background: %s\n", statusText(st))
	case "install", "uninstall", "start", "stop", "restart":
		if err := kservice.Control(s, action); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", action, err)
			os.Exit(1)
		}
		fmt.Printf("tide-background: %s ok\n", action)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (install|uninstall|start|stop|restart|status|run)\n", action)
		os.Exit(2)
	}
}

func statusText(st kservice.Status) string {
	switch st {
	case kservice.StatusRunning:
		return "running"
	case kservice.StatusStopped:
		return "stopped"
	default:
		return "unknown (not installed?)"
	}
}

func expireTestTriggers(ctx context.Context, st *store.Store, ttl time.Duration, stop func(context.Context, store.Trigger), log *slog.Logger) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		expired, err := st.ExpiredTestTriggers(ctx, time.Now().Add(-ttl))
		if err == nil {
			for i := range expired {
				stop(ctx, expired[i])
				log.Info("background: test trigger expired", "trigger", expired[i].ID, "app", expired[i].AppID)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
