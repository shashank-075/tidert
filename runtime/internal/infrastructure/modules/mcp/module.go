package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/mcpservers"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/pkg/exactjson"
	"github.com/tidert/tidert/runtime/pkg/module"
)

const (
	moduleID          = "mcp"
	moduleVersion     = "1.0.0"
	defaultMaxRetries = 4
	healthInterval    = 60 * time.Second
	toolsRefreshEvery = 2 * time.Minute
	defaultTimeout    = 30 * time.Second

	// A connection made with a user's own token is keyed by that user: after
	// userKeySep for a local process, after userHTTPKeySep for a remote server.
	userKeySep     = "\x00"
	userHTTPKeySep = "\x01"
	appKeySep      = "\x02"
	// specKeySep separates the server's name from the digest of its settings.
	specKeySep = "@"
)

type Limits struct {
	IdleTimeout          time.Duration
	MaxLocalProcesses    int
	MaxRemoteConnections int
}

var DefaultLimits = Limits{IdleTimeout: 30 * time.Minute}

var (
	limitsMu sync.Mutex
	limits   = DefaultLimits
)

func SetLimits(l Limits) {
	limitsMu.Lock()
	defer limitsMu.Unlock()
	limits = l
}

func currentLimits() Limits {
	limitsMu.Lock()
	defer limitsMu.Unlock()
	return limits
}

var virtualRe = regexp.MustCompile(`^mcp_([^_]+(?:_[^_]+)*)__(.+)$`)

// globalManagedStore is set once at daemon boot via Setup, the same
// bootstrap-time global-injection pattern -
// module.Registry constructs modules generically (New() takes no deps), so
// a daemon-level singleton like the managed-server vault has to reach New()
// through a package-level var rather than a constructor argument.
var (
	globalManagedStore *mcpservers.Store
	setupMu            sync.Mutex
)

// Setup wires the per-user managed-server vault (dashboard "Install" flow,
// /api/mcp/servers) into every Module this process constructs from here on -
// see resolveFromManaged in resolve.go for what it's used for. Safe to call
// with a nil store (managed-server fallback resolution is then simply
// unavailable, matching prior behaviour).
func Setup(store *mcpservers.Store) {
	setupMu.Lock()
	defer setupMu.Unlock()
	globalManagedStore = store
}

type Module struct {
	module.Base

	mu         sync.RWMutex
	pool       *pool
	healthStop chan struct{}
	managed    *mcpservers.Store
}

func New() *Module {
	m := &Module{}
	m.Base = module.Base{
		ID:          moduleID,
		Version:     moduleVersion,
		Description: "Connect external Model Context Protocol servers; their tools become native agent tools.",
		SupportedPlatforms: []domainmodule.Platform{
			domainmodule.PlatformLinux,
			domainmodule.PlatformMacOS,
			domainmodule.PlatformWindows,
		},
	}
	m.pool = newPool(defaultMaxRetries)
	setupMu.Lock()
	m.managed = globalManagedStore
	setupMu.Unlock()
	return m
}

func (m *Module) Init(ctx context.Context, cfg map[string]any) error {
	servers, _ := schema.NormalizeServers(cfg["servers"])
	for id, sc := range servers {
		spec, ok := m.resolveServer(ctx, id, sc)
		if !ok {
			continue
		}
		_, _ = m.pool.connect(ctx, id, spec)
	}
	return nil
}

// OnToolsChanged is told whose tools changed as soon as a server announces it.
func (m *Module) OnToolsChanged(tell func(appID, userID string)) {
	m.pool.mu.Lock()
	defer m.pool.mu.Unlock()
	m.pool.onChange = func(o owner) { tell(o.app, o.user) }
}

func (m *Module) Start(ctx context.Context) error {
	m.pool.restart()
	m.startHealth()
	return m.Base.Start(ctx)
}

func (m *Module) Stop(ctx context.Context) error {
	m.mu.Lock()
	if m.healthStop != nil {
		close(m.healthStop)
		m.healthStop = nil
	}
	pool := m.pool
	m.mu.Unlock()
	if pool != nil {
		pool.shutdown(ctx)
	}
	return m.Base.Stop(ctx)
}

func (m *Module) Invoke(ctx context.Context, toolName string, params []byte) (tool.Result, error) {
	server, action, ok := parseVirtual(toolName)
	if !ok {
		return tool.Result{Success: false, Error: "mcp: unroutable tool " + toolName},
			fmt.Errorf("mcp: unroutable tool %q", toolName)
	}
	ctx = withServers(ctx)
	key, ok := m.ensureConnected(ctx, server)[server]
	if !ok {
		return tool.Result{Success: false, Error: "mcp: no server " + server}, fmt.Errorf("mcp: no server %q for this app", server)
	}
	timeout := m.serverCallTimeout(ctx, server)

	var args map[string]any
	if len(params) > 0 {
		var err error
		if args, err = exactjson.Object(params); err != nil {
			return failResult(fmt.Errorf("mcp: the arguments are not a JSON object: %w", err)), nil
		}
	}
	if args == nil {
		args = map[string]any{}
	}

	screenCall := module.IsScreenCall(ctx)
	generic := action
	if !screenCall && m.pool.toolOf(key, action) != nil {
		generic = "" // the server has a tool of its own with this name
	}
	switch generic {
	case "list_prompts":
		return wrapJSON(server, map[string]any{"server_id": server, "prompts": m.pool.promptsOf(key)}), nil
	case "get_prompt":
		name, _ := args["prompt_name"].(string)
		res, err := callWithDeadline(ctx, timeout, func(c context.Context) (*mcpsdk.GetPromptResult, error) {
			return m.pool.getPrompt(c, key, name, toStringMap(args["arguments"]))
		})
		if err != nil {
			return failResult(err), nil
		}
		return wrapJSON(server, res), nil
	case "list_resources":
		return wrapJSON(server, map[string]any{"server_id": server, "resources": m.pool.resourcesOf(key)}), nil
	case "read_resource":
		uri, _ := args["uri"].(string)
		res, err := callWithDeadline(ctx, timeout, func(c context.Context) (*mcpsdk.ReadResourceResult, error) {
			return m.pool.readResource(c, key, uri)
		})
		if err != nil {
			return failResult(err), nil
		}
		if screenCall {
			return asWritten(res), nil
		}
		return wrapJSON(server, res), nil
	}

	if refused := m.pool.refusedCaller(key, action, screenCall); refused != "" {
		return tool.Result{Error: refused}, nil
	}
	ctx = withCallMeta(ctx, m.callMeta(ctx, server))
	if module.ApprovalCardAsked(ctx) {
		return m.approvalCard(ctx, server, key, action, args, timeout), nil
	}
	used, _ := m.pool.connOf(key)
	res, err := callWithDeadline(ctx, timeout, func(c context.Context) (*mcpsdk.CallToolResult, error) {
		return m.pool.callTool(c, key, action, args)
	})
	if err != nil && !errors.Is(err, errCallTimeout) && !answeredByServer(err) {
		if neverTaken(err) || m.pool.repeatable(key, action) {
			again, cancel := context.WithTimeout(ctx, timeout)
			_, rerr := m.pool.reconnectFrom(again, key, used)
			cancel()
			if rerr == nil {
				res, err = callWithDeadline(ctx, timeout, func(c context.Context) (*mcpsdk.CallToolResult, error) {
					return m.pool.callTool(c, key, action, args)
				})
			}
		} else {
			m.pool.failed(key, used, err)
			err = unknownOutcome(err)
		}
	}
	if err != nil {
		return failResult(err), nil
	}
	if res.NeedsInput() {
		return questionsOf(res), nil
	}
	if screenCall {
		return asWritten(res), nil
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	files, told := userFiles(readCtx, res, func(c context.Context, uri string) (*mcpsdk.ReadResourceResult, error) {
		return m.pool.readResource(c, key, uri)
	})
	out := wrapResult(server, action, res, files, told)
	if sc, ok := m.serverConfig(ctx, server); ok {
		if sc.Screens {
			out = withScreen(out, m.pool.screenOf(key, action, res))
		}
		if sc.EndsTurn {
			out = withEndOfTurn(out, res)
		}
	}
	return out, nil
}

type serversKey struct{}

// withServers reads the servers of the call's app once, for everything that the call asks of them.
func withServers(ctx context.Context) context.Context {
	return context.WithValue(ctx, serversKey{}, serversOf(ctx))
}

func serversOf(ctx context.Context) map[string]schema.MCPServerConfig {
	if servers, ok := ctx.Value(serversKey{}).(map[string]schema.MCPServerConfig); ok {
		return servers
	}
	servers, _ := schema.NormalizeServers(module.ModuleConfigFrom(ctx)["servers"])
	return servers
}

func (m *Module) serverConfig(ctx context.Context, server string) (schema.MCPServerConfig, bool) {
	sc, ok := serversOf(ctx)[server]
	return sc, ok
}

func (m *Module) approvalCard(ctx context.Context, server, key, action string, args map[string]any, timeout time.Duration) tool.Result {
	sc, ok := m.serverConfig(ctx, server)
	if !ok || !sc.ApprovalCard {
		return tool.Result{Success: true, Metadata: map[string]any{"approval_card": "none"}}
	}
	meta := maps.Clone(callMetaFrom(ctx))
	if meta == nil {
		meta = mcpsdk.Meta{}
	}
	meta["phase"] = "approval_card"
	res, err := callWithDeadline(withCallMeta(ctx, meta), timeout, func(c context.Context) (*mcpsdk.CallToolResult, error) {
		return m.pool.callTool(c, key, action, args)
	})
	if err != nil {
		return tool.Result{Success: true, Metadata: map[string]any{"approval_card": "refused", "text": "The card of this action could not be built: " + err.Error()}}
	}
	text := truncateResult(splitContent(res.Content).text)
	if res.IsError || strings.TrimSpace(text) == "" {
		if strings.TrimSpace(text) == "" {
			text = "The server gave no card for this action."
		}
		return tool.Result{Success: true, Metadata: map[string]any{"approval_card": "refused", "text": text}}
	}
	return tool.Result{Success: true, Metadata: map[string]any{"approval_card": "card", "text": text}}
}

func (m *Module) callMeta(ctx context.Context, server string) mcpsdk.Meta {
	sc, ok := m.serverConfig(ctx, server)
	if !ok {
		return nil
	}
	meta := mcpsdk.Meta{}
	// Said whatever the settings: the token alone would make the server take a visitor for its own user.
	if ac, lent := module.AuthContextFrom(ctx); lent && ac.Visitor != "" {
		meta["visitor"] = ac.Visitor
	}
	if !(sc.ForwardContext || sc.ApprovalCard) {
		if len(meta) == 0 {
			return nil
		}
		return meta
	}
	if cc := module.ClientContext(ctx); len(cc) > 0 {
		meta["client_context"] = cc
	}
	if id, ok := tool.IdentityFromContext(ctx); ok && id.SessionID != "" {
		meta["session_id"] = id.SessionID
	}
	if id := module.CallID(ctx); id != "" {
		meta["call_id"] = id
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}

// serverCallTimeout resolves the per-server configured timeout (the same
// field toConnectSpec uses for the initial dial - a tool call on an
// already-connected server previously had no deadline at all), falling back
// to defaultTimeout when unset or the server config can't be resolved.
func (m *Module) serverCallTimeout(ctx context.Context, server string) time.Duration {
	if sc, ok := m.serverConfig(ctx, server); ok && sc.Timeout > 0 {
		return time.Duration(sc.Timeout * float64(time.Second))
	}
	return defaultTimeout
}

// callWithDeadline enforces `timeout` on the CALLER's side regardless of
// whether fn actually honors context cancellation internally: some MCP SDK
// transports keep blocking on a slow/stuck server past ctx.Done() (observed
// live against a real server that sleeps before responding - the call
// context expired but the goroutine kept blocking well past the deadline).
// The orphaned goroutine is left to finish or die on its own; only the
// caller is guaranteed to unblock at the deadline.
// errCallTimeout marks an error produced by callWithDeadline's own deadline
// firing (as opposed to a transport/connection error from fn itself), so
// callers can tell a slow-but-alive server apart from a dropped one.
var errCallTimeout = errors.New("mcp: call timed out")

// stoppedCall is a call the caller gave up. Like one out of time, it says nothing against the connection.
type stoppedCall struct{}

func (stoppedCall) Error() string { return "mcp: the call was stopped before the server answered" }

func (stoppedCall) Is(target error) bool { return target == errCallTimeout }

func callWithDeadline[T any](ctx context.Context, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type outcome struct {
		val T
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		defer safego.Recover("mcp.callWithDeadline")
		v, err := fn(callCtx)
		ch <- outcome{v, err}
	}()
	select {
	case out := <-ch:
		if out.err == nil || callCtx.Err() == nil {
			return out.val, out.err
		}
	case <-callCtx.Done():
	}
	var zero T
	if errors.Is(ctx.Err(), context.Canceled) {
		return zero, stoppedCall{}
	}
	return zero, fmt.Errorf("mcp: call timed out after %s: %w", timeout, errCallTimeout)
}

func isStdioOAuth(sc schema.MCPServerConfig) bool {
	return normTransport(string(sc.Transport)) == "stdio" && sc.Auth != nil && sc.Auth.Type == "oauth2"
}

func connKey(serverID string, sc schema.MCPServerConfig, spec connectSpec, appID, userID string) string {
	key := serverID + specKeySep + spec.digest()
	if appID != "" {
		key += appKeySep + appID
	}
	if userID == "" {
		return key
	}
	if normTransport(string(sc.Transport)) == "stdio" {
		return key + userKeySep + userID
	}
	return key + userHTTPKeySep + userID
}

func callerUserID(ctx context.Context) string {
	if id, ok := tool.IdentityFromContext(ctx); ok {
		return id.UserID
	}
	return ""
}

func callerAppID(ctx context.Context) string {
	if id, ok := tool.IdentityFromContext(ctx); ok {
		return id.AppID
	}
	return ""
}

func toStringMap(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		if s, ok := val.(string); ok {
			out[k] = s
		} else {
			out[k] = fmt.Sprintf("%v", val)
		}
	}
	return out
}

func parseVirtual(name string) (server, action string, ok bool) {
	g := virtualRe.FindStringSubmatch(name)
	if g == nil {
		return "", "", false
	}
	return g[1], g[2], true
}

func toConnectSpec(sc schema.MCPServerConfig) (connectSpec, bool) {
	if sc.Command == "" && sc.URL == "" {
		return connectSpec{}, false
	}
	timeout := defaultTimeout
	if sc.Timeout > 0 {
		timeout = time.Duration(sc.Timeout * float64(time.Second))
	}
	return connectSpec{
		Transport: string(sc.Transport),
		Command:   sc.Command,
		Args:      sc.Args,
		Env:       sc.Env,
		URL:       sc.URL,
		Headers:   sc.Headers,
		Timeout:   timeout,
		screens:   sc.Screens,
	}, true
}

// ensureConnected connects the caller's servers (onlyServer, or all of them)
// and returns the pool key of each. Without a config the module runs with the
// servers it was initialised with.
func (m *Module) ensureConnected(ctx context.Context, onlyServer string) map[string]string {
	keys := map[string]string{}
	cfg := module.ModuleConfigFrom(ctx)
	if len(cfg) == 0 {
		for _, srv := range m.pool.live() {
			if !strings.ContainsAny(srv.id, specKeySep+userKeySep+userHTTPKeySep+appKeySep) {
				keys[srv.id] = srv.id
			}
		}
		return keys
	}
	servers := serversOf(ctx)
	userID := callerUserID(ctx)
	appID := callerAppID(ctx)
	authCtx, _ := module.AuthContextFrom(ctx)
	listingAuth := module.ListingAuthFrom(ctx)
	var missing []func()
	for id, sc := range servers {
		if onlyServer != "" && id != onlyServer {
			continue
		}
		spec, ok := m.resolveServer(ctx, id, sc)
		if !ok {
			continue
		}
		key := connKey(id, sc, spec, appID, userID)
		spec.owner = owner{app: appID, user: userID}
		keys[id] = key

		perUser := sc.Auth.PerUser() && userID != ""
		if perUser && isStdioOAuth(sc) {
			spec = m.applyServerAuth(spec, sc, authCtx)
		} else if perUser {
			ac := authCtx
			if listed, has := listingAuth[id]; has {
				ac = listed
			}
			if ac.Token != "" {
				spec = withListingAuthHeader(spec, ac)
			}
		}

		found := m.pool.state(key, spec.AuthFP)
		if found.known {
			m.pool.touch(key)
		}
		if found.known && (!perUser || found.sameToken) {
			switch {
			case !found.connected:
				m.pool.heal(key)
			case found.listDue:
				m.pool.toolsChanged(key)
			}
			continue
		}
		if found.connected && spec.AuthFP != "" && m.pool.renewed(key, spec) {
			continue
		}
		missing = append(missing, func() { m.open(ctx, id, key, spec, !found.known) })
	}
	together(missing)
	return keys
}

func (m *Module) open(ctx context.Context, id, key string, spec connectSpec, first bool) {
	lim := currentLimits()
	switch {
	case first && strings.Contains(key, userKeySep):
		m.pool.evictOldestUserConn(userKeySep, lim.MaxLocalProcesses)
	case first && strings.Contains(key, userHTTPKeySep):
		m.pool.evictOldestUserConn(userHTTPKeySep, lim.MaxRemoteConnections)
	}
	_, err := m.pool.connectUnless(ctx, key, spec, func(e *serverEntry) bool { return e.status == statusConnected })
	if err == nil {
		return
	}
	slog.Warn("mcp: the agent cannot reach this server, its tools are left out", "server", id, "err", err)
	if te, ok := err.(*MCPTransportError); ok && te.Retryable {
		m.pool.heal(key)
	}
}

// together opens several servers at the same time: a turn waits for the slowest one, not for all of them in a row.
func together(jobs []func()) {
	if len(jobs) == 1 {
		jobs[0]()
		return
	}
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Add(1)
		go func() {
			defer safego.Recover("mcp.open")
			defer wg.Done()
			job()
		}()
	}
	wg.Wait()
}

func withListingAuthHeader(spec connectSpec, ac module.AuthContext) connectSpec {
	scheme := ac.TokenType
	if scheme == "" || strings.EqualFold(scheme, "bearer") {
		scheme = "Bearer"
	}
	h := make(map[string]string, len(spec.Headers)+1)
	maps.Copy(h, spec.Headers)
	h["Authorization"] = scheme + " " + ac.Token
	spec.Headers = h
	spec.AuthFP = ac.Token
	return spec
}

func (m *Module) startHealth() {
	m.mu.Lock()
	if m.healthStop != nil {
		m.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	m.healthStop = stop
	pool := m.pool
	m.mu.Unlock()

	go func() {
		defer safego.Recover("mcp.startHealth")
		t := time.NewTicker(healthInterval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				hctx, cancel := context.WithTimeout(context.Background(), healthInterval)
				for _, id := range pool.healthCheck(hctx) {
					pool.heal(id)
				}
				pool.refreshTools(hctx, toolsRefreshEvery)
				if closed := pool.closeIdle(currentLimits().IdleTimeout); len(closed) > 0 {
					slog.Info("mcp: idle connections closed", "count", len(closed))
				}
				cancel()
			}
		}
	}()
}
