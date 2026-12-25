package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type mcpConn interface {
	listTools(context.Context) ([]*mcpsdk.Tool, error)
	callTool(context.Context, string, any) (*mcpsdk.CallToolResult, error)
	listResources(context.Context) ([]*mcpsdk.Resource, error)
	listPrompts(context.Context) ([]*mcpsdk.Prompt, error)
	getPrompt(context.Context, string, map[string]string) (*mcpsdk.GetPromptResult, error)
	readResource(context.Context, string) (*mcpsdk.ReadResourceResult, error)
	ping(context.Context) error
	close() error
}

type liveServer struct {
	id           string
	tools        []*mcpsdk.Tool
	hasPrompts   bool
	hasResources bool
}

type serverStatus string

const (
	statusConnected    serverStatus = "connected"
	statusError        serverStatus = "error"
	statusDisconnected serverStatus = "disconnected"
)

const (
	capTimeout  = 15 * time.Second
	pingTimeout = 10 * time.Second
)

type serverEntry struct {
	id        string
	spec      connectSpec
	conn      mcpConn
	tools     []*mcpsdk.Tool
	resources []*mcpsdk.Resource
	prompts   []*mcpsdk.Prompt
	status    serverStatus
	errMsg    string
	createdAt time.Time
	usedAt    atomic.Int64
	lastPing  time.Time
	toolsAt   time.Time
	failures  int
}

type serverSnapshot struct {
	ID        string
	Status    serverStatus
	Tools     int
	Resources int
	Prompts   int
	Err       string
}

func (e *serverEntry) snapshot() serverSnapshot {
	return serverSnapshot{
		ID: e.id, Status: e.status, Err: e.errMsg,
		Tools: len(e.tools), Resources: len(e.resources), Prompts: len(e.prompts),
	}
}

type pool struct {
	connMu     sync.Mutex
	mu         sync.RWMutex
	entries    map[string]*serverEntry
	maxRetries int
	base       time.Duration
	maxWait    time.Duration
	dialFn     func(context.Context, connectSpec) (mcpConn, error)
	now        func() time.Time
	rngMu      sync.Mutex
	rng        *rand.Rand
	// relisting holds the servers being listed again, and whether another change came meanwhile.
	relistMu  sync.Mutex
	relisting map[string]bool
	onChange  func(owner)
}

func newPool(maxRetries int) *pool {
	return &pool{
		entries:    map[string]*serverEntry{},
		relisting:  map[string]bool{},
		maxRetries: maxRetries,
		base:       time.Second,
		maxWait:    30 * time.Second,
		dialFn:     defaultDial,
		now:        time.Now,
		rng:        rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

func defaultDial(ctx context.Context, spec connectSpec) (mcpConn, error) {
	c, err := dial(ctx, spec)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (p *pool) getEntry(id string) *serverEntry {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.entries[id]
}

func (p *pool) putEntry(ent *serverEntry) {
	p.mu.Lock()
	p.entries[ent.id] = ent
	p.mu.Unlock()
}

func (p *pool) connect(ctx context.Context, id string, spec connectSpec) (serverSnapshot, error) {
	p.connMu.Lock()
	defer p.connMu.Unlock()

	// The old connection serves calls until the new entry replaces it, then closes once they end: closing it before
	// the dial failed every call made meanwhile with "client is closing".
	old := p.getEntry(id)
	retireOld := func() {
		if old != nil && old.conn != nil {
			_ = old.conn.close()
		}
	}

	spec.changed = func() { p.toolsChanged(id) }
	c, err := p.dialFn(ctx, spec)
	c = share(c)
	if err != nil {
		ent := &serverEntry{id: id, spec: spec, status: statusError, errMsg: err.Error(), createdAt: p.now()}
		p.putEntry(ent)
		retireOld()
		return ent.snapshot(), classify(err)
	}
	ent := &serverEntry{id: id, spec: spec, conn: c, status: statusConnected, createdAt: p.now(), lastPing: p.now()}
	p.refreshCaps(ctx, ent)
	p.putEntry(ent)
	retireOld()
	return ent.snapshot(), nil
}

func (p *pool) refreshCaps(ctx context.Context, ent *serverEntry) {
	tctx, cancel := context.WithTimeout(ctx, capTimeout)
	defer cancel()
	if tools, err := ent.conn.listTools(tctx); err == nil || len(tools) > 0 {
		ent.tools = tools
		ent.toolsAt = p.now()
	}
	if res, err := ent.conn.listResources(tctx); err == nil || len(res) > 0 {
		ent.resources = res
	}
	if pr, err := ent.conn.listPrompts(tctx); err == nil || len(pr) > 0 {
		ent.prompts = pr
	}
}

func (p *pool) disconnect(_ context.Context, id string) serverSnapshot {
	p.connMu.Lock()
	defer p.connMu.Unlock()
	ent := p.getEntry(id)
	if ent != nil && ent.conn != nil {
		_ = ent.conn.close()
	}
	p.mu.Lock()
	delete(p.entries, id)
	p.mu.Unlock()
	return serverSnapshot{ID: id, Status: statusDisconnected}
}

func (p *pool) reconnect(ctx context.Context, id string) (serverSnapshot, error) {
	return p.reconnectFrom(ctx, id, nil)
}

func (p *pool) reconnectFrom(ctx context.Context, id string, used mcpConn) (serverSnapshot, error) {
	p.connMu.Lock()
	defer p.connMu.Unlock()
	old := p.getEntry(id)
	if used != nil && old != nil && old.status == statusConnected && old.conn != nil && old.conn != used {
		return old.snapshot(), nil
	}
	if old == nil {
		return serverSnapshot{ID: id, Status: statusError, Err: "unknown server"}, transportErr("server not found: %s", serverName(id))
	}
	spec := old.spec
	var lastErr error
	for attempt := 0; attempt <= p.maxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return old.snapshot(), classify(ctx.Err())
			case <-time.After(p.backoff(attempt)):
			}
		}
		c, err := p.dialFn(ctx, spec)
		c = share(c)
		if err != nil {
			lastErr = err
			if te, ok := err.(*MCPTransportError); ok && !te.Retryable {
				break
			}
			continue
		}
		ent := &serverEntry{id: id, spec: spec, conn: c, status: statusConnected, createdAt: p.now(), lastPing: p.now()}
		p.refreshCaps(ctx, ent)
		if old.conn != nil {
			_ = old.conn.close()
		}
		p.putEntry(ent)
		return ent.snapshot(), nil
	}
	p.mu.Lock()
	old.status = statusError
	if lastErr != nil {
		old.errMsg = lastErr.Error()
	}
	old.failures++
	snap := old.snapshot()
	p.mu.Unlock()
	return snap, classify(lastErr)
}

func (p *pool) backoff(attempt int) time.Duration {
	d := min(p.base*time.Duration(1<<uint(attempt-1)), p.maxWait)
	p.rngMu.Lock()
	jitter := time.Duration(p.rng.Float64() * 0.2 * float64(d))
	p.rngMu.Unlock()
	return d + jitter
}

// serverName is the name of a server as the app wrote it: a pool key also
// holds a digest and a user id, which no message shows.
func serverName(key string) string {
	if i := strings.IndexAny(key, specKeySep+userKeySep+userHTTPKeySep+appKeySep); i >= 0 {
		return key[:i]
	}
	return key
}

func notConnected(key string, ent *serverEntry) error {
	te := transportErr("server not connected: %s", serverName(key))
	if ent != nil && ent.errMsg != "" {
		te = transportErr("server not connected: %s: %s", serverName(key), ent.errMsg)
	}
	te.unsent = true
	return te
}

func (p *pool) toolOf(id, name string) *mcpsdk.Tool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	ent := p.entries[id]
	if ent == nil {
		return nil
	}
	for _, t := range ent.tools {
		if t != nil && t.Name == name {
			return t
		}
	}
	return nil
}

func (p *pool) repeatable(id, tool string) bool {
	t := p.toolOf(id, tool)
	return t != nil && t.Annotations != nil && (t.Annotations.ReadOnlyHint || t.Annotations.IdempotentHint)
}

func (p *pool) callTool(ctx context.Context, id, tool string, args any) (*mcpsdk.CallToolResult, error) {
	c, release, ok := p.acquire(id)
	if !ok {
		return nil, notConnected(id, p.getEntry(id))
	}
	defer release()
	return c.callTool(ctx, tool, args)
}

func (p *pool) connOf(id string) (mcpConn, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	e := p.entries[id]
	if e == nil || e.status != statusConnected || e.conn == nil {
		return nil, false
	}
	return e.conn, true
}

// acquire takes a hold on the server's connection under the pool's read lock: a swap, which takes the write lock,
// then sees the call and leaves the connection open until release. Taken after the lookup, the hold could come too
// late and the call land on a connection just closed.
func (p *pool) acquire(id string) (mcpConn, func(), bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	e := p.entries[id]
	if e == nil || e.status != statusConnected || e.conn == nil {
		return nil, nil, false
	}
	e.usedAt.Store(p.now().UnixNano())
	if s, ok := e.conn.(*sharedConn); ok {
		s.hold()
		return s.mcpConn, s.done, true
	}
	return e.conn, func() {}, true
}

func (p *pool) getPrompt(ctx context.Context, id, name string, args map[string]string) (*mcpsdk.GetPromptResult, error) {
	c, release, ok := p.acquire(id)
	if !ok {
		return nil, notConnected(id, p.getEntry(id))
	}
	defer release()
	return c.getPrompt(ctx, name, args)
}

func (p *pool) readResource(ctx context.Context, id, uri string) (*mcpsdk.ReadResourceResult, error) {
	c, release, ok := p.acquire(id)
	if !ok {
		return nil, notConnected(id, p.getEntry(id))
	}
	defer release()
	return c.readResource(ctx, uri)
}

func (p *pool) promptsOf(id string) []*mcpsdk.Prompt {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e := p.entries[id]; e != nil {
		return e.prompts
	}
	return nil
}

func (p *pool) resourcesOf(id string) []*mcpsdk.Resource {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e := p.entries[id]; e != nil {
		return e.resources
	}
	return nil
}

func (p *pool) live() []liveServer {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]liveServer, 0, len(p.entries))
	for _, e := range p.entries {
		if e.status == statusConnected || len(e.tools) > 0 {
			out = append(out, liveServer{
				id: e.id, tools: e.tools,
				hasPrompts: len(e.prompts) > 0, hasResources: len(e.resources) > 0,
			})
		}
	}
	return out
}

func (e *serverEntry) lastUsed() time.Time {
	last := e.createdAt
	if u := e.usedAt.Load(); u > last.UnixNano() {
		last = time.Unix(0, u)
	}
	return last
}

func (e *serverEntry) busy() bool {
	s, ok := e.conn.(*sharedConn)
	return ok && s.busy()
}

func openedOnDemand(id string) bool {
	return strings.ContainsAny(id, appKeySep+userKeySep+userHTTPKeySep)
}

func (p *pool) touch(id string) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if e := p.entries[id]; e != nil {
		e.usedAt.Store(p.now().UnixNano())
	}
}

func (p *pool) closeIdle(idle time.Duration) []string {
	if idle <= 0 {
		return nil
	}
	cutoff := p.now().Add(-idle)
	p.connMu.Lock()
	defer p.connMu.Unlock()
	p.mu.Lock()
	var gone []*serverEntry
	for id, e := range p.entries {
		if openedOnDemand(id) && e.lastUsed().Before(cutoff) && !e.busy() {
			gone = append(gone, e)
			delete(p.entries, id)
		}
	}
	p.mu.Unlock()
	ids := make([]string, 0, len(gone))
	for _, e := range gone {
		if e.conn != nil {
			_ = e.conn.close()
		}
		ids = append(ids, e.id)
	}
	return ids
}

func (p *pool) get(id string) (*serverEntry, bool) {
	ent := p.getEntry(id)
	return ent, ent != nil
}

func (p *pool) evictOldestUserConn(sep string, max int) {
	if max <= 0 {
		return
	}
	p.connMu.Lock()
	defer p.connMu.Unlock()
	p.mu.RLock()
	count := 0
	var oldestID string
	var oldestAt time.Time
	for id, e := range p.entries {
		if !strings.Contains(id, sep) {
			continue
		}
		count++
		last := e.lastUsed()
		if oldestID == "" || last.Before(oldestAt) {
			oldestID, oldestAt = id, last
		}
	}
	p.mu.RUnlock()
	if count < max || oldestID == "" {
		return
	}
	if ent := p.getEntry(oldestID); ent != nil && ent.conn != nil {
		_ = ent.conn.close()
	}
	p.mu.Lock()
	delete(p.entries, oldestID)
	p.mu.Unlock()
}

func (p *pool) servers() []serverSnapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]serverSnapshot, 0, len(p.entries))
	for _, e := range p.entries {
		out = append(out, e.snapshot())
	}
	return out
}

func (p *pool) healthCheck(ctx context.Context) []string {
	p.mu.RLock()
	ids := make([]string, 0, len(p.entries))
	for id := range p.entries {
		ids = append(ids, id)
	}
	p.mu.RUnlock()

	var failed []string
	for _, id := range ids {
		ent := p.getEntry(id)
		if ent == nil || ent.conn == nil {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := ent.conn.ping(pctx)
		cancel()
		p.mu.Lock()
		if err != nil {
			ent.status = statusError
			ent.errMsg = err.Error()
		} else {
			ent.status = statusConnected
			ent.lastPing = p.now()
		}
		p.mu.Unlock()
		if err != nil {
			failed = append(failed, id)
		}
	}
	return failed
}

func (p *pool) refreshTools(ctx context.Context, every time.Duration) bool {
	p.mu.RLock()
	due := make([]string, 0, len(p.entries))
	for id, e := range p.entries {
		if e.conn != nil && e.status == statusConnected && p.now().Sub(e.toolsAt) >= every {
			due = append(due, id)
		}
	}
	p.mu.RUnlock()
	changed := false
	for _, id := range due {
		if ctx.Err() != nil {
			break
		}
		changed = p.relist(id) || changed
	}
	return changed
}

func toolsFingerprint(tools []*mcpsdk.Tool) string {
	raw, err := json.Marshal(tools)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (p *pool) shutdown(_ context.Context) {
	p.connMu.Lock()
	defer p.connMu.Unlock()
	p.mu.Lock()
	conns := make([]mcpConn, 0, len(p.entries))
	for _, e := range p.entries {
		if e.conn != nil {
			conns = append(conns, e.conn)
		}
	}
	p.entries = map[string]*serverEntry{}
	p.mu.Unlock()

	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Add(1)
		go func(c mcpConn) {
			defer safego.Recover("mcp.shutdown")
			defer wg.Done()
			_ = c.close()
		}(c)
	}
	done := make(chan struct{})
	go func() {
		defer safego.Recover("mcp.shutdown")
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}
