package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/application/toolname"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/mcpservers"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type mcpCatalog struct {
	registry *module.Registry
	apps     appmgr.Manager
	oauth    *mcpoauth.Service
	managed  *mcpservers.Store
	servers  sync.Map // app id -> *mcpAppServers

	mu sync.RWMutex
	// users holds one small entry per (app, user); the tools themselves are in sets, one per distinct toolset of an
	// app, shared by every user who has exactly those tools. Most users of an app have the same ones: 327 tools take
	// 512 KB, which each user used to hold for as long as the process ran.
	users     map[string]*mcpUser
	sets      map[string]*mcpToolset
	lastSweep time.Time

	now      func() time.Time
	onChange func(appID string)
}

// mcpToolset is read-only once shared. Its specs are its own app's: another app's server of the same name never
// decides the risk of this app's tools.
type mcpToolset struct {
	key     string
	actions []policy.AvailableAction
	specs   map[string]*tool.Spec
	users   int
}

type mcpUser struct {
	set        *mcpToolset
	fetchedAt  time.Time
	usedAt     time.Time
	refreshing bool
	// again: a change was announced during a refresh, which may have read the tools before it.
	again bool
	// seenAt is when each MCP server (its module id) last listed tools: a server that does not answer a listing keeps
	// its last tools for mcpKeepUnreachable.
	seenAt map[string]time.Time
}

// mcpForgetUser is how long the tools of a user who sends nothing are remembered. Past it their next message lists
// them again, as their first one did.
const mcpForgetUser = 24 * time.Hour

// mcpSweepEvery bounds how often the idle users are looked for, so that a wave of new users does not pay for it.
const mcpSweepEvery = time.Minute

const mcpCatalogFresh = 2 * time.Minute

// mcpKeepUnreachable: how long a server that stops answering its listing keeps its last tools. A listing it does not
// answer drops all of them, and an empty list stored over the good one refused every call to its tools (2026-12-03,
// 138 calls in one turn: « tool spec unavailable »). Past this, the server is gone and its tools go too.
const mcpKeepUnreachable = 30 * time.Minute

// mcpRelistAfter: a call to a tool the cache lacks lists the servers again at once, at most this often, instead of
// being refused until the background refresh.
const mcpRelistAfter = 15 * time.Second

func newMCPCatalog(reg *module.Registry, apps appmgr.Manager, oauth *mcpoauth.Service, managed *mcpservers.Store) *mcpCatalog {
	return &mcpCatalog{
		registry: reg, apps: apps, oauth: oauth, managed: managed,
		users: map[string]*mcpUser{},
		sets:  map[string]*mcpToolset{},
		now:   time.Now,
	}
}

func (mc *mcpCatalog) injectListingAuth(ctx context.Context, appID, userID string, cfg map[string]any) context.Context {
	if mc.oauth == nil {
		return ctx
	}
	servers, _ := schema.NormalizeServers(cfg["servers"])
	byServer := make(map[string]module.AuthContext)
	for id, sc := range servers {
		if !sc.Auth.PerUser() {
			continue
		}
		ac := mc.oauth.ListingAuthContext(ctx, sc.Auth, userID, appID, id)
		if ac == nil {
			continue
		}
		byServer[id] = module.AuthContext{
			Token:        ac.Token,
			TokenType:    ac.TokenType,
			EnvTokenVar:  ac.EnvTokenVar,
			ExpiresAt:    ac.ExpiresAt,
			Provider:     ac.Provider,
			RefreshToken: ac.RefreshToken,
			Scope:        ac.Scope,
			ClientID:     ac.ClientID,
			ClientSecret: ac.ClientSecret,
		}
	}
	if len(byServer) == 0 {
		return ctx
	}
	return module.WithListingAuth(ctx, byServer)
}

func (mc *mcpCatalog) forApp(appID, userID string) []policy.AvailableAction {
	if mc == nil || mc.registry == nil || appID == "" {
		return nil
	}
	cacheKey := appID + "\x00" + userID
	now := mc.now()
	mc.mu.Lock()
	u := mc.users[cacheKey]
	var actions []policy.AvailableAction
	stale := false
	if u != nil {
		actions = u.set.actions
		u.usedAt = now
		stale = now.Sub(u.fetchedAt) >= mcpCatalogFresh && !u.refreshing
		u.refreshing = u.refreshing || stale
	}
	mc.mu.Unlock()
	if stale {
		safego.Go("server.refresh", func() { mc.refresh(appID, userID, cacheKey) })
	}
	if u != nil {
		return actions
	}
	return mc.store(cacheKey, mc.fetch(appID, userID)).actions
}

func (mc *mcpCatalog) refresh(appID, userID, cacheKey string) {
	actions := mc.fetch(appID, userID)
	mc.mu.RLock()
	before := ""
	if u := mc.users[cacheKey]; u != nil {
		before = u.set.key
	}
	mc.mu.RUnlock()
	set := mc.store(cacheKey, actions)
	mc.mu.RLock()
	onChange := mc.onChange
	mc.mu.RUnlock()
	if onChange != nil && set.key != before {
		onChange(appID)
	}
}

// store keeps the tools a listing returned for one user, and returns the toolset they now share.
func (mc *mcpCatalog) store(cacheKey string, actions []policy.AvailableAction) *mcpToolset {
	now := mc.now()
	seen := make(map[string]time.Time)
	for i := range actions {
		seen[actions[i].Module] = now
	}
	mc.mu.RLock()
	if u := mc.users[cacheKey]; u != nil {
		for _, a := range u.set.actions {
			if _, listed := seen[a.Module]; listed {
				continue
			}
			if at, ok := u.seenAt[a.Module]; ok && now.Sub(at) < mcpKeepUnreachable {
				actions = append(actions, a) // its server did not answer this listing: keep its last tools
			}
		}
		for mod, at := range u.seenAt {
			if _, listed := seen[mod]; !listed && now.Sub(at) < mcpKeepUnreachable {
				seen[mod] = at
			}
		}
	}
	mc.mu.RUnlock()

	appID, _, _ := strings.Cut(cacheKey, "\x00")
	key := appID + "\x00" + digestToolset(actions) // outside the lock: it reads every definition

	mc.mu.Lock()
	defer mc.mu.Unlock()
	set := mc.sets[key]
	if set == nil {
		set = &mcpToolset{key: key, actions: actions, specs: make(map[string]*tool.Spec, len(actions))}
		for i := range actions {
			if actions[i].Spec != nil {
				set.specs[actions[i].Spec.Name] = actions[i].Spec
			}
		}
		mc.sets[key] = set
	}
	set.users++
	if old := mc.users[cacheKey]; old != nil {
		mc.release(old.set)
	}
	next := &mcpUser{set: set, fetchedAt: now, usedAt: now, seenAt: seen}
	if old := mc.users[cacheKey]; old != nil && old.again {
		next.refreshing = true
		_, userID, _ := strings.Cut(cacheKey, "\x00")
		safego.Go("server.refresh", func() { mc.refresh(appID, userID, cacheKey) })
	}
	mc.users[cacheKey] = next
	mc.forgetIdle(now)
	return set
}

// toolsChanged reads one user's tools again at once, in the background: their next message finds the new ones.
func (mc *mcpCatalog) toolsChanged(appID, userID string) {
	if mc == nil {
		return
	}
	cacheKey := appID + "\x00" + userID
	mc.mu.Lock()
	u := mc.users[cacheKey]
	start := u != nil && !u.refreshing
	if u != nil {
		u.again = u.refreshing
		u.refreshing = true
	}
	mc.mu.Unlock()
	if start {
		safego.Go("server.refresh", func() { mc.refresh(appID, userID, cacheKey) })
	}
}

// release drops a toolset once no user has it. The caller holds the lock.
func (mc *mcpCatalog) release(set *mcpToolset) {
	if set.users--; set.users <= 0 {
		delete(mc.sets, set.key)
	}
}

// forgetIdle drops the users unseen for mcpForgetUser. The caller holds the lock.
func (mc *mcpCatalog) forgetIdle(now time.Time) {
	if now.Sub(mc.lastSweep) < mcpSweepEvery {
		return
	}
	mc.lastSweep = now
	for k, u := range mc.users {
		if now.Sub(u.usedAt) >= mcpForgetUser {
			mc.release(u.set)
			delete(mc.users, k)
		}
	}
}

// digestToolset identifies a toolset by every tool's whole definition, whatever the order its servers answered in,
// and leaves each definition's own digest on it. Definitions kept from an earlier listing already carry theirs: they
// are shared and are not written again.
func digestToolset(actions []policy.AvailableAction) string {
	all := make([]string, 0, len(actions))
	for i := range actions {
		a := actions[i]
		d := ""
		if a.Spec != nil {
			if a.Spec.Digest == "" {
				raw, _ := json.Marshal(a.Spec)
				sum := sha256.Sum256(raw)
				a.Spec.Digest = string(sum[:])
			}
			d = a.Spec.Digest
		}
		all = append(all, a.Module+"\x00"+a.Action+"\x00"+d)
	}
	sort.Strings(all)
	h := sha256.New()
	for _, l := range all {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return string(h.Sum(nil))
}

func (mc *mcpCatalog) lookupSpec(appID, userID, moduleID, action string) *tool.Spec {
	if mc == nil || appID == "" {
		return nil
	}
	mc.forApp(appID, userID)
	key, name := appID+"\x00"+userID, moduleID+"."+action
	if s := mc.spec(key, name); s != nil {
		return s
	}
	mc.mu.Lock()
	u := mc.users[key]
	due := u == nil || (mc.now().Sub(u.fetchedAt) >= mcpRelistAfter && !u.refreshing)
	if due && u != nil {
		u.refreshing = true
	}
	mc.mu.Unlock()
	if !due {
		return nil
	}
	mc.refresh(appID, userID, key)
	return mc.spec(key, name)
}

func (mc *mcpCatalog) spec(key, name string) *tool.Spec {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	if u := mc.users[key]; u != nil {
		return u.set.specs[name]
	}
	return nil
}

func (mc *mcpCatalog) invalidate(appID string) {
	if mc == nil {
		return
	}
	mc.mu.Lock()
	defer mc.mu.Unlock()
	prefix := appID + "\x00"
	for k, u := range mc.users {
		if appID == "" || strings.HasPrefix(k, prefix) {
			mc.release(u.set)
			delete(mc.users, k)
		}
	}
}

func (mc *mcpCatalog) fetch(appID, userID string) []policy.AvailableAction {
	// Copy before mutating: appMCPConfig returns the app's own live
	// Definition.Tools.Modules["mcp"].Config map, shared across every caller
	// of this app - writing a merged "servers" value into it directly would
	// leak one user's managed servers into every other user's (and every
	// future anonymous) view of the same app.
	cfg := cloneShallow(mc.appMCPConfig(appID))
	mc.mergeManagedServers(cfg, userID)
	if len(cfg) == 0 {
		return nil
	}
	mod, err := mc.registry.Get("mcp")
	if err != nil || mod == nil {
		return nil
	}
	if n, ok := mod.(module.ToolsChangedNotifier); ok { // in this process; a worker reports through the gateway
		n.OnToolsChanged(mc.toolsChanged)
	}
	ctx := module.WithModuleConfig(context.Background(), cfg)
	ctx = tool.WithIdentity(ctx, tool.Identity{AppID: appID, ModuleID: "mcp", UserID: userID})
	ctx = mc.injectListingAuth(ctx, appID, userID, cfg)

	specs := mcpLiveSpecs(ctx, mod)
	out := make([]policy.AvailableAction, 0, len(specs))
	for i := range specs {
		modID, action := toolname.SplitFQN(toolname.Canonicalize(specs[i].Name))
		if modID == "" || action == "" {
			continue
		}
		fqn := specs[i]
		fqn.Name = modID + "." + action
		out = append(out, policy.AvailableAction{Module: modID, Action: action, Spec: &fqn})
	}
	return out
}

// mergeManagedServers adds a bare entry for every MCP server the calling
// user has personally installed (POST /api/mcp/servers) that the app's own
// static tools.modules.mcp.config.servers doesn't already declare. A bare
// entry (no command/url/transport of its own) is exactly what
// mcp.Module.resolveServer treats as "try the caller's managed vault first"
// - this only makes that existing, already-tested resolution path reachable
// from real discovery, it does not duplicate its credential handling.
func cloneShallow(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (mc *mcpCatalog) mergeManagedServers(cfg map[string]any, userID string) {
	if mc.managed == nil || userID == "" {
		return
	}
	list, err := mc.managed.List(context.Background(), userID)
	if err != nil || len(list) == 0 {
		return
	}
	existing, _ := schema.NormalizeServers(cfg["servers"])
	merged := make(map[string]any, len(existing)+len(list))
	for id, sc := range existing {
		b, err := json.Marshal(sc)
		if err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal(b, &m) == nil {
			merged[id] = m
		}
	}
	for _, srv := range list {
		if _, declared := merged[srv.ServerID]; declared {
			continue
		}
		merged[srv.ServerID] = map[string]any{}
	}
	cfg["servers"] = merged
}

func (mc *mcpCatalog) appDefinition(appID string) *schema.AppDefinition {
	if mc.apps == nil {
		return nil
	}
	rt, err := mc.apps.Get(context.Background(), appID)
	if err != nil || rt == nil {
		return nil
	}
	return rt.Definition
}

func mcpConfigOf(def *schema.AppDefinition) map[string]any {
	if def == nil || def.Tools == nil {
		return nil
	}
	return def.Tools.Modules["mcp"].Config
}

func (mc *mcpCatalog) appMCPConfig(appID string) map[string]any {
	return mcpConfigOf(mc.appDefinition(appID))
}

type mcpAppServers struct {
	def     *schema.AppDefinition
	servers map[string]schema.MCPServerConfig
}

// appServers reads the servers an app declares once per installed version: every call of an MCP tool asks for them. The
// map is shared, callers only read it.
func (mc *mcpCatalog) appServers(appID string) map[string]schema.MCPServerConfig {
	def := mc.appDefinition(appID)
	if def == nil {
		mc.servers.Delete(appID)
		return nil
	}
	if known, ok := mc.servers.Load(appID); ok && known.(*mcpAppServers).def == def {
		return known.(*mcpAppServers).servers
	}
	servers, _ := schema.NormalizeServers(mcpConfigOf(def)["servers"])
	mc.servers.Store(appID, &mcpAppServers{def: def, servers: servers})
	return servers
}

func mcpLiveSpecs(ctx context.Context, mod domainmodule.Module) []tool.Spec {
	if pm, ok := mod.(interface {
		Tools(context.Context) []tool.Spec
	}); ok {
		return pm.Tools(ctx)
	}
	if lt, ok := mod.(domainmodule.LiveTooler); ok {
		return lt.LiveTools(ctx)
	}
	return nil
}

func isMCPModule(moduleID string) bool {
	return moduleID == "mcp" || strings.HasPrefix(moduleID, "mcp_")
}
