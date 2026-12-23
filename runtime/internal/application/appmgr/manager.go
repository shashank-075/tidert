package appmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/mode"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

type App struct {
	AppID       string `json:"app_id"`
	Name        string `json:"name"`
	ShortName   string `json:"short_name,omitempty"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	// I18n: per-locale overrides for name/short_name/description, carried verbatim
	// from app.yaml (opaque to the daemon — the frontend resolves the active
	// locale). Empty/absent → the default fields above are used, unchanged.
	I18n     json.RawMessage `json:"i18n,omitempty"`
	Category string          `json:"category,omitempty"`
	Author   string          `json:"author,omitempty"`
	Icon     string          `json:"icon,omitempty"`
	Color    string          `json:"color,omitempty"`
	Enabled  bool            `json:"enabled"`
	// Visibility: production (default) | debug. See InstallOpts.
	Visibility string `json:"visibility,omitempty"`

	// Hidden keeps the app out of the user-facing catalog (home / agents list)
	// while it stays runnable when opened directly.
	Hidden bool `json:"hidden,omitempty"`
	// OwnerUserID set for Craft and test installs; used for debug ACL and ?mine=1.
	OwnerUserID string `json:"owner_user_id,omitempty"`
	// LegacyPublic grandfathers a production app installed before per-owner
	// visibility shipped - see VisibleToCaller and db/migrate.go's backfill.
	LegacyPublic bool `json:"legacy_public,omitempty"`
	// TeamID shares this app with that team's active members. See
	// server.appVisible, which extends VisibleToCaller with this check.
	TeamID string `json:"team_id,omitempty"`
	// PublisherUserID is immutable after the first install.
	PublisherUserID string `json:"publisher_user_id,omitempty"`
	// Origin: studio | craft | builtin | hub | empty (legacy).
	Origin string `json:"origin,omitempty"`
	// Source is the URI this app was installed from; an upgrade reinstalls
	// from it when the caller supplies none.
	Source       string                     `json:"source,omitempty"`
	Mode         string                     `json:"mode,omitempty"`
	Background   bool                       `json:"background"`
	Channel      bool                       `json:"channel"`
	Modes        []AppMode                  `json:"modes,omitempty"`
	DefaultMode  string                     `json:"default_mode,omitempty"`
	BYOK         bool                       `json:"byok"`
	BYOKLocked   bool                       `json:"byok_locked"`
	BYOKEditable bool                       `json:"byok_editable"`
	InstalledAt  time.Time                  `json:"installed_at"`
	UpdatedAt    time.Time                  `json:"updated_at"`
	Activity     *schema.ActivityPanelBlock `json:"activity,omitempty"`
	// LatestVersion / UpdateAvailable come from the cached column the
	// background version-check job maintains (see version_check.go) - never
	// a live Hub call on this hot path. Empty/false until the first check
	// has run for this app.
	LatestVersion   string   `json:"latest_version,omitempty"`
	UpdateAvailable bool     `json:"update_available"`
	Warnings        []string `json:"-"`
}

type RuntimeApp struct {
	Meta       *App
	Definition *schema.AppDefinition
	BundleDir  string
}

func (a *RuntimeApp) InjectIntent() bool {
	if a == nil || a.Definition == nil || a.Definition.UI == nil ||
		a.Definition.UI.ToolCalls == nil || a.Definition.UI.ToolCalls.InjectIntent == nil {
		return false
	}
	return *a.Definition.UI.ToolCalls.InjectIntent
}

func (a *RuntimeApp) Spoken() bool {
	return a != nil && a.Definition != nil && a.Definition.Runtime != nil && a.Definition.Runtime.Mode == schema.ModeVoice
}

type Manager interface {
	Install(ctx context.Context, source, userJWT string) (*App, error)

	// InstallWithOpts is Install plus visibility/owner/origin. Zero opts = Install.
	InstallWithOpts(ctx context.Context, source, userJWT string, opts InstallOpts) (*App, error)

	// Promote flips a debug install owned by userID to production (keeps owner for ?mine=1).
	Promote(ctx context.Context, appID, userID string) (*App, error)

	Upgrade(ctx context.Context, appID, source, userJWT string) (*App, error)

	Uninstall(ctx context.Context, appID string, purge bool) error

	Enable(ctx context.Context, appID string) error
	Disable(ctx context.Context, appID string) error

	SetBYOK(ctx context.Context, appID string, enabled bool) error

	SetDisplayName(ctx context.Context, appID, name string) error

	Reload(ctx context.Context, appID string) error

	List(ctx context.Context, includeDisabled bool) ([]App, error)

	ListDisabled(ctx context.Context) ([]App, error)

	GetApp(ctx context.Context, appID string) (*App, error)

	Get(ctx context.Context, appID string) (*RuntimeApp, error)

	GetManifest(ctx context.Context, appID string) (*schema.AppDefinition, error)

	Bootstrap(ctx context.Context) error

	BrokenApps() []BrokenApp
}

type BrokenApp struct {
	AppID      string    `json:"app_id"`
	Version    string    `json:"version,omitempty"`
	Reason     string    `json:"reason"`
	DetectedAt time.Time `json:"detected_at"`
}

type Config struct {
	DB       *gorm.DB
	Root     string
	Compiler *compiler.Compiler
	Logger   *slog.Logger
	// Channel "server" enables versioned re-seed of builtins listed in
	// channels.yaml. Cloud hosts should also set this (or Cloud below).
	Channel string
	// Cloud is server.cloud: multi-tenant hosts always re-seed server builtins
	// so embedded app upgrades (e.g. latex web/dist) land without a manual
	// tide install. Desktop/dev leave this false so local installs stick.
	Cloud     bool
	NoGateway bool
	Install   []string
}

type gormManager struct {
	cfg Config

	locks sync.Map

	snap atomic.Pointer[snapshot]

	brokenMu sync.Mutex
	broken   map[string]BrokenApp

	metaCache      sync.Map
	metaRefreshing sync.Map
}

const (
	appMetaTTL   = 5 * time.Second
	appMetaStale = time.Minute
)

type cachedAppMeta struct {
	meta App
	at   time.Time
}

func (m *gormManager) markBroken(appID, version, reason string) {
	m.brokenMu.Lock()
	defer m.brokenMu.Unlock()
	if m.broken == nil {
		m.broken = map[string]BrokenApp{}
	}
	if _, seen := m.broken[appID]; !seen {
		m.broken[appID] = BrokenApp{AppID: appID, Version: version, Reason: reason, DetectedAt: time.Now().UTC()}
	}
}

func (m *gormManager) clearBroken(appID string) {
	m.brokenMu.Lock()
	defer m.brokenMu.Unlock()
	delete(m.broken, appID)
}

func (m *gormManager) BrokenApps() []BrokenApp {
	m.brokenMu.Lock()
	defer m.brokenMu.Unlock()
	out := make([]BrokenApp, 0, len(m.broken))
	for _, b := range m.broken {
		out = append(out, b)
	}
	return out
}

type snapshot struct {
	apps map[string]*RuntimeApp
}

func New(cfg Config) (Manager, error) {
	if cfg.DB == nil {
		return nil, fmt.Errorf("appmgr: nil DB")
	}
	if cfg.Root == "" {
		return nil, fmt.Errorf("appmgr: empty Root")
	}
	if cfg.Compiler == nil {
		return nil, fmt.Errorf("appmgr: nil Compiler")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	m := &gormManager{cfg: cfg}
	m.snap.Store(&snapshot{apps: map[string]*RuntimeApp{}})
	return m, nil
}

func (m *gormManager) lockFor(appID string) *sync.Mutex {
	v, _ := m.locks.LoadOrStore(appID, &sync.Mutex{})
	return v.(*sync.Mutex)
}

func (m *gormManager) readSnapshot() *snapshot {
	return m.snap.Load()
}

func (m *gormManager) swapSnapshot(appID string, ra *RuntimeApp) {
	m.clearBroken(appID)
	m.metaCache.Delete(appID)
	for {
		old := m.snap.Load()
		next := &snapshot{apps: make(map[string]*RuntimeApp, len(old.apps)+1)}
		for k, v := range old.apps {
			if k == appID {
				continue
			}
			next.apps[k] = v
		}
		if ra != nil {
			next.apps[appID] = ra
		}
		if m.snap.CompareAndSwap(old, next) {
			return
		}
	}
}

// marshalAppI18n serializes the compiled app.yaml `i18n` map for the DB column.
// Returns "" when there's nothing to store, so an app without i18n keeps an empty
// column and behaves exactly as before.
func marshalAppI18n(m map[string]schema.AppMetaI18n) string {
	if len(m) == 0 {
		return ""
	}
	b, err := json.Marshal(m)
	if err != nil || string(b) == "null" || string(b) == "{}" {
		return ""
	}
	return string(b)
}

func metaFromRow(r *models.App) *App {
	shortName := r.ShortName
	if r.DisplayName != "" {
		shortName = r.DisplayName
	}
	vis := r.Visibility
	if vis == "" {
		vis = VisibilityProduction
	}
	var i18n json.RawMessage
	if s := strings.TrimSpace(r.I18n); s != "" && s != "null" && s != "{}" {
		i18n = json.RawMessage(s)
	}
	return &App{
		AppID:           r.AppID,
		Name:            r.Name,
		ShortName:       shortName,
		Version:         r.Version,
		Description:     r.Description,
		I18n:            i18n,
		Category:        r.Category,
		Author:          r.Author,
		Icon:            r.Icon,
		Color:           r.Color,
		Enabled:         r.Enabled,
		Visibility:      vis,
		Hidden:          r.Hidden,
		OwnerUserID:     r.OwnerUserID,
		LegacyPublic:    r.LegacyPublic,
		TeamID:          r.TeamID,
		PublisherUserID: r.PublisherUserID,
		Origin:          r.Origin,
		Source:          r.Source,
		BYOK:            r.BYOK,
		InstalledAt:     r.InstalledAt,
		UpdatedAt:       r.UpdatedAt,
		LatestVersion:   r.LatestKnownVersion,
		UpdateAvailable: r.LatestKnownVersion != "" && r.LatestKnownVersion != r.Version,
	}
}

// VisibleToCaller reports whether an app should appear in list/get for userID.
// A production app is visible to everyone only if it has no owner (builtin)
// or is grandfathered (LegacyPublic) - an owned production app is otherwise
// private to its owner, same as debug. Unknown non-debug visibility values
// still fail open (no surprise 404s).
func VisibleToCaller(app *App, userID string) bool {
	if app == nil {
		return false
	}
	vis := app.Visibility
	if vis == "" || vis == VisibilityProduction {
		if app.OwnerUserID == "" || app.LegacyPublic {
			return true
		}
		return userID != "" && app.OwnerUserID == userID
	}
	if vis != VisibilityDebug {
		return true // unknown → fail open like production (no surprise 404s)
	}
	return userID != "" && app.OwnerUserID == userID
}

// RunnableByCaller reports whether userID may create sessions against the app.
func RunnableByCaller(app *App, userID string) bool {
	return VisibleToCaller(app, userID)
}

type AppMode struct {
	ID          string                     `json:"id"`
	Label       string                     `json:"label,omitempty"`
	Description string                     `json:"description,omitempty"`
	Icon        string                     `json:"icon,omitempty"`
	Accent      string                     `json:"accent,omitempty"`
	I18n        map[string]schema.ModeI18n `json:"i18n,omitempty"`
}

func deriveModes(def *schema.AppDefinition) (modes []AppMode, defaultMode string) {
	if def == nil || def.Runtime == nil || len(def.Runtime.Modes) == 0 {
		return nil, ""
	}
	order := def.Runtime.ModesOrder
	if len(order) == 0 {
		order = make([]string, 0, len(def.Runtime.Modes))
		for id := range def.Runtime.Modes {
			order = append(order, id)
		}
	}
	modes = make([]AppMode, 0, len(order))
	for _, id := range order {
		md, ok := def.Runtime.Modes[id]
		if !ok {
			continue
		}
		modes = append(modes, AppMode{
			ID:          id,
			Label:       md.Label,
			Description: md.Description,
			Icon:        md.Icon,
			Accent:      md.Accent,
			I18n:        md.I18n,
		})
	}
	defaultMode = mode.DefaultModeID(def.Runtime.Modes, order, def.Runtime.DefaultMode)
	return modes, defaultMode
}

func deriveMode(def *schema.AppDefinition) (mode string, background bool) {
	if def == nil {
		return "", false
	}
	mode = string(def.App.Mode)
	if def.Runtime != nil && def.Runtime.Mode != "" {
		mode = string(def.Runtime.Mode)
	}
	switch mode {
	case "background", "one_shot", "pipeline":
		background = true
	}
	if def.Tools != nil {
		if _, ok := def.Tools.Modules["channels"]; ok {
			background = true
		}
	}
	if def.Runtime != nil && len(def.Runtime.Triggers) > 0 {
		background = true
	}
	return mode, background
}

func (m *gormManager) enrichMeta(meta *App) {
	if meta == nil {
		return
	}
	if ra, ok := m.readSnapshot().apps[meta.AppID]; ok && ra != nil {
		meta.Mode, meta.Background = deriveMode(ra.Definition)
		meta.Channel = ra.Definition != nil && ra.Definition.Channel != nil
		meta.Modes, meta.DefaultMode = deriveModes(ra.Definition)
		if ra.Definition != nil && ra.Definition.UI != nil {
			meta.Activity = ra.Definition.UI.Activity
		}
		editable := BYOKEditable(ra.Definition, !m.cfg.Cloud)
		meta.BYOKLocked = !editable
		meta.BYOKEditable = editable
	}
}

func lockedConfig(def *schema.AppDefinition) *schema.LockedConfig {
	if def == nil || def.Runtime == nil {
		return nil
	}
	return def.Runtime.Locked
}

// bringsOwnModel: an agent of the app names its own model key or server.
func bringsOwnModel(def *schema.AppDefinition) bool {
	if def == nil {
		return false
	}
	for _, a := range def.Agents {
		if a.Brain.Credential != nil {
			return true
		}
		for _, k := range []string{"api_key", "base_url"} {
			if v, ok := a.Brain.Config[k].(string); ok && strings.TrimSpace(v) != "" {
				return true
			}
		}
	}
	return false
}

func BYOKPinned(def *schema.AppDefinition) (pinned bool, value bool) {
	lc := lockedConfig(def)
	if lc == nil || lc.BYOK == nil {
		return false, false
	}
	return true, *lc.BYOK
}

func BYOKEditable(def *schema.AppDefinition, desktop bool) bool {
	lc := lockedConfig(def)
	if lc != nil && lc.BYOKEditable != nil {
		return *lc.BYOKEditable
	}
	if lc != nil && lc.BYOK != nil {
		return false
	}
	return desktop
}
