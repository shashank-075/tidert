package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/runtime/internal/application/background/adapter"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/cron"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/discord"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/primitives"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/rss"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/telegram"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/webhook"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/whatsapp"
	"github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/background/processor"
	"github.com/tidert/tidert/runtime/internal/application/background/store"
)

type appManifest struct {
	App struct {
		AppID string `yaml:"app_id"`
	} `yaml:"app"`
	AppID string `yaml:"app_id"`
	Tools struct {
		Modules struct {
			Channels struct {
				Config channels.ModuleConfig `yaml:"config"`
			} `yaml:"channels"`
		} `yaml:"modules"`
	} `yaml:"tools"`
}

type AppChannels struct {
	AppID  string
	Config channels.ModuleConfig
}

func ScanApps(dir string) ([]AppChannels, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []AppChannels
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if vis, err := os.ReadFile(filepath.Join(dir, e.Name(), ".tide", "visibility")); err == nil {
			if strings.TrimSpace(string(vis)) == "debug" {
				continue
			}
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name(), "app.yaml"))
		if err != nil {
			continue
		}
		var m appManifest
		if yaml.Unmarshal(data, &m) != nil {
			continue
		}
		cfg := m.Tools.Modules.Channels.Config
		if len(cfg.Providers) == 0 {
			continue
		}
		cfg.Normalize()
		appID := firstNonEmpty(m.App.AppID, m.AppID, e.Name())
		out = append(out, AppChannels{AppID: appID, Config: cfg})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AppID < out[j].AppID })
	return out, nil
}

// PluginProvider is a provider that names a channel plugin, with its placeholders resolved.
type PluginProvider struct {
	AppID        string
	Name         string
	Channel      string
	Accounts     bool
	Config       map[string]any
	Conversation channels.ConversationConfig
	// Err is set when a secret could not be read, unlike one that is not set.
	Err error
}

// PluginProviders lists the providers served by channel plugins.
func PluginProviders(apps []AppChannels, env func(string) string, secret func(appID, key string) (string, error)) []PluginProvider {
	var out []PluginProvider
	for _, app := range apps {
		var failed error
		resolve := func(name string) string {
			if key, ok := strings.CutPrefix(name, "TIDE_BG_SECRET_"); ok {
				v, err := secret(app.AppID, key)
				if err != nil {
					failed = err
				}
				if v != "" {
					return v
				}
			}
			return env(name)
		}
		for _, name := range sortedKeys(app.Config.Providers) {
			pc := app.Config.Providers[name]
			if pc.Channel == "" || !pc.IsEnabled() {
				continue
			}
			failed = nil
			config, _ := resolveAuth(pc.Config, resolve).(map[string]any)
			pc.Conversation.Key = cfgStr(map[string]any{"key": pc.Conversation.Key}, "key", resolve)
			resolver := &pc.Conversation.Users.Resolver
			resolver.URL = cfgStr(map[string]any{"url": resolver.URL}, "url", resolve)
			resolver.Secret = cfgStr(map[string]any{"secret": resolver.Secret}, "secret", resolve)
			events := &pc.Conversation.Events
			events.URL = cfgStr(map[string]any{"url": events.URL}, "url", resolve)
			events.Secret = cfgStr(map[string]any{"secret": events.Secret}, "secret", resolve)
			out = append(out, PluginProvider{AppID: app.AppID, Name: name, Channel: pc.Channel, Accounts: pc.Accounts, Config: config, Conversation: pc.Conversation, Err: failed})
		}
	}
	return out
}

type Plan struct {
	Triggers  []processor.TriggerSpec
	Webhooks  []webhook.Provider
	Crons     []cron.Provider
	Feeds     []rss.Provider
	Telegrams []telegram.Provider
	WhatsApps []whatsapp.Provider
	Discords  []discord.Provider
	Warnings  []string
}

func BuildPlan(apps []AppChannels, env func(string) string, secret func(appID, key string) string) Plan {
	if env == nil {
		env = func(string) string { return "" }
	}
	var p Plan
	for _, app := range apps {
		appID := app.AppID
		env := env
		if secret != nil {
			base := env
			env = func(name string) string {
				if key, ok := strings.CutPrefix(name, "TIDE_BG_SECRET_"); ok {
					if v := secret(appID, key); v != "" {
						return v
					}
				}
				return base(name)
			}
		}
		for _, name := range sortedKeys(app.Config.Providers) {
			pc := app.Config.Providers[name]
			if !pc.IsEnabled() || pc.Channel != "" {
				continue
			}
			spec := processor.TriggerSpec{
				AppID:        app.AppID,
				Provider:     name,
				Adapter:      pc.Adapter,
				DefaultAgent: app.Config.DefaultAgent,
				SecretFilter: app.Config.FilterSecrets(),
				Activation:   pc.Activation,
				Config:       pc.Config,
			}
			switch pc.Adapter {
			case "webhook":
				p.Webhooks = append(p.Webhooks, webhookProvider(name, pc.Config, env))
			case "cron":
				if cp, ok := cronProvider(app.AppID, name, pc.Config, &p); ok {
					p.Crons = append(p.Crons, cp)
					spec.Schedule = cfgStr(pc.Config, "schedule", env)
				}
			case "rss":
				// Do NOT arm a manifest (ownerless) feed: an rss poll runs agent
				// turns, so it must stay dormant until a user arms it for their
				// account (then it re-arms per-user from the DB, like cron). Leaving
				// it out of the plan keeps rss.New empty so nothing auto-arms at boot.
			case "telegram":
				// Skip when the bot token is empty. A per-user token ({{secret.token}})
				// is unresolved at manifest-build time (no user context), so appending
				// it here would arm a phantom tokenless poll loop that just spams
				// getUpdates 404 forever — one dead goroutine per app at scale. The
				// real per-user provider is armed from the DB (loadChannelsFromDB). A
				// genuinely app-level hardcoded token still resolves non-empty and is
				// kept.
				if tp := telegramProvider(app.AppID, name, pc.Config, env); strings.TrimSpace(tp.Token) != "" {
					p.Telegrams = append(p.Telegrams, tp)
				}
			case "whatsapp":
				p.WhatsApps = append(p.WhatsApps, whatsappProvider(app.AppID, name, pc.Config, env))
			case "discord":
				if dp := discordProvider(app.AppID, name, pc.Config, env); strings.TrimSpace(dp.Token) != "" {
					p.Discords = append(p.Discords, dp)
				}
			case "connector":
				// A connector trigger runs agent turns and resolves per-user tokens
				// via the Hub, so it stays dormant at manifest time (no user context)
				// and arms per-user from the DB (loadConnectorsFromDB), like rss/cron.
			case "primitives":
			default:
				p.Warnings = append(p.Warnings, "provider "+name+": adapter "+pc.Adapter+" not wired (V1: webhook|cron|rss|telegram|whatsapp|discord|connector)")
			}
			p.Triggers = append(p.Triggers, spec)
		}
	}
	return p
}

func WebhookProviderFromConfig(name string, cfg map[string]any) webhook.Provider {
	return webhookProvider(name, cfg, nil)
}

func RSSProviderFromConfig(appID, name string, cfg map[string]any) rss.Provider {
	return rssProvider(appID, name, cfg, nil)
}

func TelegramProviderFromConfig(appID, name string, cfg map[string]any) telegram.Provider {
	return telegramProvider(appID, name, cfg, nil)
}

func DiscordProviderFromConfig(appID, name string, cfg map[string]any) discord.Provider {
	return discordProvider(appID, name, cfg, nil)
}

func WhatsAppProviderFromConfig(appID, name string, cfg map[string]any) whatsapp.Provider {
	return whatsappProvider(appID, name, cfg, nil)
}

func webhookProvider(name string, cfg map[string]any, env func(string) string) webhook.Provider {
	return webhook.Provider{
		Name:            name,
		Path:            cfgStr(cfg, "inbound_path", env),
		Auth:            cfgStr(cfg, "auth", env),
		Secret:          cfgStr(cfg, "signature_secret", env),
		SigHeader:       cfgStr(cfg, "signature_header", env),
		SignatureScheme: cfgStr(cfg, "signature_scheme", env),
		APIKey:          cfgStr(cfg, "api_key", env),
		APIKeyHeader:    cfgStr(cfg, "api_key_header", env),
		MaxBytes:        cfgInt(cfg, "max_payload_bytes"),
		CallbackURL:     cfgStr(cfg, "callback_url", env),
		AllowPrivate:    cfgBool(cfg, "allow_private_callbacks"),
	}
}

func cronProvider(appID, name string, cfg map[string]any, p *Plan) (cron.Provider, bool) {
	expr := cfgStr(cfg, "schedule", nil)
	sched, err := cron.ParseIn(expr, cfgStr(cfg, "timezone", nil))
	if err != nil {
		p.Warnings = append(p.Warnings, "provider "+name+": bad cron schedule "+err.Error())
		return cron.Provider{}, false
	}
	return cron.Provider{AppID: appID, Name: name, Schedule: sched}, true
}

func rssProvider(appID, name string, cfg map[string]any, env func(string) string) rss.Provider {
	sec := cfgInt(cfg, "interval")
	if sec <= 0 {
		sec = 300
	}
	return rss.Provider{
		AppID:     appID,
		Name:      name,
		URL:       cfgStr(cfg, "url", env),
		CursorKey: processor.TriggerID(appID, name),
		Interval:  time.Duration(sec) * time.Second,
	}
}

func telegramProvider(appID, name string, cfg map[string]any, env func(string) string) telegram.Provider {
	sec := cfgInt(cfg, "interval")
	if sec <= 0 {
		sec = 1
	}
	return telegram.Provider{
		AppID:     appID,
		Name:      name,
		Token:     cfgStr(cfg, "token", env),
		CursorKey: processor.TriggerID(appID, name),
		Interval:  time.Duration(sec) * time.Second,
		APIBase:   cfgStr(cfg, "api_base", env),
	}
}

func resolveAuth(raw any, env func(string) string) any {
	if env == nil {
		return raw
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = placeholderRe.ReplaceAllStringFunc(s, func(match string) string {
				g := placeholderRe.FindStringSubmatch(match)
				if g[1] == "secret" {
					return env("TIDE_BG_SECRET_" + g[2])
				}
				return env(g[2])
			})
		} else {
			out[k] = v
		}
	}
	return out
}

func cfgMap(cfg map[string]any, key string) map[string]any {
	if v, ok := cfg[key].(map[string]any); ok {
		return v
	}
	return nil
}

func discordProvider(appID, name string, cfg map[string]any, env func(string) string) discord.Provider {
	return discord.Provider{
		AppID:   appID,
		Name:    name,
		Token:   cfgStr(cfg, "token", env),
		Intents: int(cfgInt(cfg, "intents")),
		APIBase: cfgStr(cfg, "api_base", env),
	}
}

func whatsappProvider(appID, name string, cfg map[string]any, env func(string) string) whatsapp.Provider {
	return whatsapp.Provider{
		AppID:         appID,
		Name:          name,
		Path:          cfgStr(cfg, "inbound_path", env),
		AppSecret:     cfgStr(cfg, "app_secret", env),
		VerifyToken:   cfgStr(cfg, "verify_token", env),
		AccessToken:   cfgStr(cfg, "access_token", env),
		PhoneNumberID: cfgStr(cfg, "phone_number_id", env),
		APIBase:       cfgStr(cfg, "api_base", env),
		APIVersion:    cfgStr(cfg, "api_version", env),
	}
}

type storeCursors struct{ st *store.Store }

func (c storeCursors) Cursor(ctx context.Context, key string) string {
	tr, err := c.st.GetTrigger(ctx, key)
	if err != nil {
		return ""
	}
	return tr.Cursor
}

func (c storeCursors) SetCursor(ctx context.Context, key, value string) error {
	return c.st.SetCursor(ctx, key, value)
}

func Arm(ctx context.Context, st *store.Store, plan Plan, daemonURL string, log *slog.Logger) (*processor.Manager, *adapter.Registry, error) {
	if log == nil {
		log = slog.Default()
	}
	reg := adapter.NewRegistry()
	if len(plan.Webhooks) > 0 {
		reg.Register(webhook.New(plan.Webhooks))
	}
	if len(plan.Crons) > 0 {
		reg.Register(cron.New(plan.Crons))
	}
	if len(plan.Feeds) > 0 {
		reg.Register(rss.New(plan.Feeds, storeCursors{st: st}, log))
	}
	if len(plan.Telegrams) > 0 {
		reg.Register(telegram.New(plan.Telegrams, storeCursors{st: st}, log))
	}
	if len(plan.WhatsApps) > 0 {
		reg.Register(whatsapp.New(plan.WhatsApps, log))
	}
	if len(plan.Discords) > 0 {
		reg.Register(discord.New(plan.Discords, log))
	}

	if daemonURL != "" {
		reg.Register(primitives.New(daemonURL, log))
	}
	mgr := processor.NewManager(st, reg)
	for _, t := range plan.Triggers {
		if _, err := mgr.Arm(ctx, t); err != nil {
			return nil, nil, err
		}
	}
	for _, w := range plan.Warnings {
		log.Warn("background: discovery", "warn", w)
	}
	log.Info("background: armed channels",
		"apps_triggers", len(plan.Triggers), "webhooks", len(plan.Webhooks),
		"crons", len(plan.Crons), "feeds", len(plan.Feeds),
		"telegram", len(plan.Telegrams), "whatsapp", len(plan.WhatsApps),
		"discord", len(plan.Discords),
		"primitives", daemonURL != "")
	return mgr, reg, nil
}

func Rescan(ctx context.Context, mgr *processor.Manager, dir string, every time.Duration, env func(string) string, log *slog.Logger) {
	if every <= 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			apps, err := ScanApps(dir)
			if err != nil {
				continue
			}
			plan := BuildPlan(apps, env, nil)
			for _, tr := range plan.Triggers {
				_, _ = mgr.Arm(ctx, tr)
			}
		}
	}
}

var placeholderRe = regexp.MustCompile(`\{\{\s*(env|secret)\.([A-Za-z0-9_]+)\s*\}\}`)

func cfgStr(cfg map[string]any, key string, env func(string) string) string {
	s, _ := cfg[key].(string)
	if s == "" || env == nil {
		return s
	}
	return placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
		g := placeholderRe.FindStringSubmatch(m)
		if g[1] == "secret" {
			return env("TIDE_BG_SECRET_" + g[2])
		}
		return env(g[2])
	})
}

func cfgBool(cfg map[string]any, key string) bool {
	v, ok := cfg[key]
	if !ok {
		return false
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "true" || b == "1" || b == "yes"
	default:
		return false
	}
}

func cfgInt(cfg map[string]any, key string) int64 {
	switch v := cfg[key].(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	default:
		return 0
	}
}

func NewBaseRegistry(ca *cron.Adapter) *adapter.Registry {
	reg := adapter.NewRegistry()
	reg.Register(ca)
	return reg
}

var channelAdapterNames = map[string]bool{
	"discord":  true,
	"telegram": true,
	"webhook":  true,
	"rss":      true,
	"whatsapp": true,
}

func RegisterChannelAdapters(reg *adapter.Registry, plan Plan, st *store.Store, log *slog.Logger) (*rss.Adapter, *telegram.Adapter, *whatsapp.Adapter, *discord.Adapter) {
	if log == nil {
		log = slog.Default()
	}
	ra := rss.New(plan.Feeds, storeCursors{st: st}, log)
	ta := telegram.New(plan.Telegrams, storeCursors{st: st}, log)
	wsa := whatsapp.New(plan.WhatsApps, log)
	da := discord.New(plan.Discords, log)
	reg.Register(ra)
	reg.Register(ta)
	reg.Register(wsa)
	reg.Register(da)
	return ra, ta, wsa, da
}

func ChannelTriggers(plan Plan) []processor.TriggerSpec {
	out := make([]processor.TriggerSpec, 0, len(plan.Triggers))
	for _, t := range plan.Triggers {
		if channelAdapterNames[t.Adapter] {
			out = append(out, t)
		}
	}
	return out
}

func ArmFromDB(ctx context.Context, st *store.Store, reg *adapter.Registry, log *slog.Logger) (*processor.Manager, error) {
	if log == nil {
		log = slog.Default()
	}
	mgr := processor.NewManager(st, reg)
	triggers, err := st.AllTriggers(ctx, "", true)
	if err != nil {
		return nil, fmt.Errorf("background: load triggers from DB: %w", err)
	}
	for _, t := range triggers {
		var spec processor.TriggerSpec
		if t.ConfigJSON != "" {
			_ = json.Unmarshal([]byte(t.ConfigJSON), &spec)
		}
		if spec.AppID == "" {
			spec.AppID = t.AppID
		}
		if spec.Provider == "" {
			spec.Provider = t.Provider
		}
		if spec.Adapter == "" {
			spec.Adapter = t.Adapter
		}
		// The route key is per-user (ChannelProviderName). ConfigJSON may not
		// carry BoundUserID, so take it from the stored row — otherwise the boot
		// route binds on the bare provider and never matches the per-user event.
		if spec.BoundUserID == "" {
			spec.BoundUserID = t.BoundUserID
		}
		mgr.RouteTrigger(spec, t.ID)
	}
	log.Info("background: armed from DB", "triggers", len(triggers))
	return mgr, nil
}

func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
