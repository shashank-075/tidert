package processor

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/background/adapter"
	"github.com/tidert/tidert/runtime/internal/application/background/store"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

func TriggerID(appID, provider string) string {
	sum := sha1.Sum([]byte(appID + "\x00" + provider))
	return "trg-" + hex.EncodeToString(sum[:8])
}

// TriggerIDForUser derives a trigger id that is UNIQUE per user. A plain
// TriggerID(app, provider) is shared by every user of the same app+provider, so
// each user's registration overwrote the previous one — leaving a single trigger
// owned by whoever armed last, and forcing every user's events through it. When
// a channel binds to a specific user (a per-user webhook URL), include that user
// so each gets their own durable trigger row and their own isolated route.
func TriggerIDForUser(appID, provider, boundUserID string) string {
	if boundUserID == "" {
		return TriggerID(appID, provider)
	}
	sum := sha1.Sum([]byte(appID + "\x00" + provider + "\x00" + boundUserID))
	return "trg-" + hex.EncodeToString(sum[:8])
}

// ChannelProviderName is the per-user KEY for a poll-based channel (telegram,
// discord). Their adapters key the poll loop, the getUpdates cursor, the intake
// event's provider, and the reply lookup all on the provider name; the inbound
// route is keyed on app+provider too. The manifest name ("telegram") is shared
// by every user of the app, so without a per-user discriminator only the first
// user's bot arms and every event routes to a single trigger. Suffixing with a
// short hash of the bound user id gives each user their own poll loop, cursor,
// and route, while the STORED trigger.Provider stays the bare manifest name (so
// UI/secrets lookups by provider still work). Non-bound triggers keep the bare
// name unchanged. The separator is "." — safe in session ids and URL paths.
// This must be applied identically wherever a per-user route key or adapter
// name is derived (route binding + adapter arm/disarm/boot) so all agree.
func ChannelProviderName(provider, boundUserID string) string {
	provider = strings.TrimSpace(provider)
	boundUserID = strings.TrimSpace(boundUserID)
	if provider == "" || boundUserID == "" {
		return provider
	}
	// 8 bytes (64 bits): a birthday collision needs ~2^32 (4B) users, so it is
	// negligible for the millions/​billions a single daemon may serve. A shorter
	// hash would collide two users onto ONE poll loop + route — a cross-tenant
	// leak — well within reach at that scale. Matches TriggerIDForUser's width.
	sum := sha1.Sum([]byte(boundUserID))
	return provider + "." + hex.EncodeToString(sum[:8])
}

// perUserChannelAdapter is the set of channel adapters whose poll loop, cursor,
// intake event, reply lookup AND inbound route are all keyed per-user (via
// ChannelProviderName). Keep this in lockstep with the arm/disarm/boot sites so
// the route key and the emitted event always agree. Webhook is absent because it
// routes by a per-user inbound path already. telegram/discord/connector bind a
// per-user credential (bot token / OAuth connector). cron belongs here too: a
// cron runs AGENT TURNS on a schedule, so it must never fire ownerless (that
// would run under the service identity with nobody having asked) — it is armed
// only when bound to a user and then runs under THAT user's account, exactly
// like a channel. rss is here for the same reason: a feed poll runs agent turns,
// so it too is dormant until a user arms it, then runs under that user. whatsapp
// is absent — it delivers over a shared inbound path (byPath), so true isolation
// needs per-user paths (webhook-style), a distinct change; it is left bare on
// BOTH sides (consistent) until then.
var perUserChannelAdapter = map[string]bool{
	"telegram":  true,
	"discord":   true,
	"connector": true,
	"cron":      true,
	"rss":       true,
}

type Manager struct {
	store    *store.Store
	registry *adapter.Registry
	// routes maps a stable intake key ("webhook:/path" or "appID\x00provider") → app/trigger.
	mu     sync.RWMutex
	routes map[string]route
}

type route struct{ appID, triggerID string }

func NewManager(st *store.Store, reg *adapter.Registry) *Manager {
	return &Manager{store: st, registry: reg, routes: map[string]route{}}
}

func (m *Manager) Arm(ctx context.Context, spec TriggerSpec) (string, error) {
	return m.arm(ctx, spec, "channel", true, false)
}

func (m *Manager) ArmSchedule(ctx context.Context, spec TriggerSpec) (string, error) {
	return m.arm(ctx, spec, "schedule", true, false)
}

// ArmTestOnly arms exactly like a production Arm - real cron tick, real
// webhook route, real polling - the row is only *labeled* TestOnly so the UI
// can show a debug badge and tell it apart. There is deliberately no
// behavioral gate here: an "Install for Test" app that doesn't run for real
// proves nothing about whether it'll work once published. The caller must
// still register it with the live adapter, same as a production Arm.
func (m *Manager) ArmTestOnly(ctx context.Context, spec TriggerSpec) (string, error) {
	return m.arm(ctx, spec, "channel", true, true)
}

func (m *Manager) arm(ctx context.Context, spec TriggerSpec, kind string, enabled, testOnly bool) (string, error) {
	// Per-user when the channel is bound to a user (webhook per-user URL), so
	// each user gets their own trigger row instead of overwriting a shared one.
	id := TriggerIDForUser(spec.AppID, spec.Provider, spec.BoundUserID)

	prev, prevErr := m.store.GetTrigger(ctx, id)
	if prevErr == nil && prev.ConfigJSON != "" {
		var old TriggerSpec
		if json.Unmarshal([]byte(prev.ConfigJSON), &old) == nil && len(old.Config) > 0 {
			if spec.Config == nil {
				spec.Config = map[string]any{}
			}
			for k, v := range old.Config {
				if cur, ok := spec.Config[k]; !ok || cur == nil || cur == "" {
					spec.Config[k] = v
				}
			}
		}
	}
	// A redeploy/autosave re-pushing this trigger's config (the only path
	// that calls Arm/ArmSchedule/ArmTestOnly) must not silently resurrect a
	// trigger the user explicitly paused - preserve an existing disabled
	// row's Enabled=false instead of overwriting it with the caller's
	// hard-coded "true". A trigger with no prior row (first-ever arm) still
	// starts enabled.
	if prevErr == nil && !prev.Enabled {
		enabled = false
	}
	appPaused := prevErr == nil && prev.AppPaused
	cfg, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	tr := &store.Trigger{
		ID:           id,
		AppID:        spec.AppID,
		Provider:     spec.Provider,
		Adapter:      spec.Adapter,
		ConfigJSON:   string(cfg),
		Enabled:      enabled,
		TestOnly:     testOnly,
		AppPaused:    appPaused,
		Kind:         kind,
		BoundUserID:  spec.BoundUserID,
		CredentialID: spec.CredentialID,
	}
	if err := m.store.UpsertTrigger(ctx, tr); err != nil {
		return "", err
	}
	m.bindRoute(spec, tr.ID)
	return tr.ID, nil
}

// Route registers an already-persisted trigger (boot from DB). Prefer
// RouteTrigger when ConfigJSON is available so webhook paths disambiguate.
func (m *Manager) Route(appID, provider, triggerID string) {
	m.bindRoute(TriggerSpec{AppID: appID, Provider: provider}, triggerID)
}

// RouteTrigger binds a full trigger spec into the intake map.
func (m *Manager) RouteTrigger(spec TriggerSpec, triggerID string) {
	m.bindRoute(spec, triggerID)
}

func (m *Manager) bindRoute(spec TriggerSpec, triggerID string) {
	m.mu.Lock()
	m.routes[routeKeyFromSpec(spec)] = route{appID: spec.AppID, triggerID: triggerID}
	m.mu.Unlock()
}

func routeKeyFromSpec(spec TriggerSpec) string {
	if path := inboundPathOf(spec); path != "" {
		return "webhook:" + path
	}
	// Per-user route key ONLY for adapters whose arm is also per-user
	// (perUserChannelAdapter). The event those adapters emit carries the same
	// per-user provider name, so route and event agree. Every other adapter
	// (cron, rss, whatsapp, …) keeps the bare provider on BOTH sides —
	// leaving them exactly as before, never a per-user route with a bare event.
	provider := spec.Provider
	if perUserChannelAdapter[strings.ToLower(strings.TrimSpace(spec.Adapter))] {
		provider = ChannelProviderName(spec.Provider, spec.BoundUserID)
	}
	return spec.AppID + "\x00" + provider
}

func routeKeyFromEvent(ev adapter.Event) string {
	if strings.EqualFold(ev.Adapter, "webhook") {
		if path, _ := ev.Metadata["path"].(string); strings.TrimSpace(path) != "" {
			return "webhook:" + strings.TrimSpace(path)
		}
	}
	return ev.AppID + "\x00" + ev.Provider
}

func inboundPathOf(spec TriggerSpec) string {
	if spec.Adapter != "" && !strings.EqualFold(spec.Adapter, "webhook") {
		return ""
	}
	if spec.Config == nil {
		return ""
	}
	path, _ := spec.Config["inbound_path"].(string)
	return strings.TrimSpace(path)
}

func (m *Manager) Sink() adapter.Sink {
	return func(ctx context.Context, ev adapter.Event) error {
		key := routeKeyFromEvent(ev)
		m.mu.RLock()
		rt, ok := m.routes[key]
		routeKeys := make([]string, 0, len(m.routes))
		if !ok {
			for k := range m.routes {
				routeKeys = append(routeKeys, k)
			}
		}
		m.mu.RUnlock()
		if !ok {
			return fmt.Errorf("intake: no armed trigger for %q (available: %v)", key, routeKeys)
		}
		payload, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		dedup := ev.DedupKey
		if dedup == "" {
			dedup = uuid.NewString()
		}
		_, _, err = m.store.Enqueue(ctx, store.NewJob{
			AppID:     rt.appID,
			TriggerID: rt.triggerID,
			Provider:  ev.Provider,
			DedupKey:  ev.Provider + ":" + dedup,
			Payload:   payload,
		})
		return err
	}
}

func (m *Manager) Start(ctx context.Context) error {
	sink := m.Sink()
	for _, ad := range m.registry.All() {
		go func(a adapter.Adapter) {
			defer safego.Recover("processor.Start")
			_ = a.Start(ctx, sink)
		}(ad)
	}
	<-ctx.Done()
	return nil
}

type httpAdapter interface{ Handler() http.Handler }

func (m *Manager) Handler() http.Handler {
	var hs []http.Handler
	for _, ad := range m.registry.All() {
		if h, ok := ad.(httpAdapter); ok {
			hs = append(hs, h.Handler())
		}
	}
	if len(hs) == 0 {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range hs {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusNotFound {
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
				return
			}
		}
		http.NotFound(w, r)
	})
}
