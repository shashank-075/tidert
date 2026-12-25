package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	// startTimeout is the time of a local server, which may have to install itself first, and of a repair.
	startTimeout = 2 * time.Minute
	// healWhileUsed is how long after its last use a failed connection is still opened again. The next use starts anew.
	healWhileUsed = 5 * time.Minute
	// relistOnRenewal is how old a list may be when its user comes with another token, which may open other tools.
	relistOnRenewal = 30 * time.Second
	// checksAtOnce bounds the background checks: one server that hangs then delays no other.
	checksAtOnce = 32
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
	// print identifies the tools, to tell a change.
	print string
	// triedAt is when the last attempt to connect ended, and failures how many failed in a row.
	triedAt  time.Time
	failures int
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
	mu      sync.RWMutex
	entries map[string]*serverEntry
	stopped bool
	stop    chan struct{}
	// opening holds one lock per connection being opened: a server that hangs makes only its own callers wait.
	openingMu  sync.Mutex
	opening    map[string]*opening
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
	healing   map[string]bool
	onChange  func(owner)
}

type opening struct {
	turn    chan struct{}
	callers int
}

func newPool(maxRetries int) *pool {
	return &pool{
		entries:    map[string]*serverEntry{},
		stop:       make(chan struct{}),
		opening:    map[string]*opening{},
		relisting:  map[string]bool{},
		healing:    map[string]bool{},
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

// putEntry stores a connection. A pool that has stopped takes none: it would never be closed.
func (p *pool) putEntry(ent *serverEntry) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return false
	}
	p.entries[ent.id] = ent
	return true
}

// restart lets a pool that was stopped take connections again.
func (p *pool) restart() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		p.stopped, p.stop = false, make(chan struct{})
	}
}

// turnOf waits for the other callers that open the same connection.
func (p *pool) turnOf(ctx context.Context, id string) (done func(), err error) {
	p.openingMu.Lock()
	o := p.opening[id]
	if o == nil {
		o = &opening{turn: make(chan struct{}, 1)}
		p.opening[id] = o
	}
	o.callers++
	p.openingMu.Unlock()
	leave := func() {
		p.openingMu.Lock()
		defer p.openingMu.Unlock()
		if o.callers--; o.callers == 0 {
			delete(p.opening, id)
		}
	}
	select {
	case o.turn <- struct{}{}:
		return func() { <-o.turn; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// dial opens a connection within a bounded time: a server that takes the request and says nothing would hold its
// caller for as long as the turn lasts.
func (p *pool) dial(ctx context.Context, spec connectSpec) (mcpConn, error) {
	limit := spec.Timeout
	if limit <= 0 {
		limit = defaultTimeout
	}
	if normTransport(spec.Transport) == "stdio" {
		limit = max(limit, startTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type outcome struct {
		conn mcpConn
		err  error
	}
	dialled := make(chan outcome)
	go func() {
		defer safego.Recover("mcp.dial")
		c, err := p.dialFn(ctx, spec)
		select {
		case dialled <- outcome{c, err}:
		case <-ctx.Done():
			if err == nil && c != nil {
				_ = c.close()
			}
		}
	}()
	select {
	case out := <-dialled:
		return share(out.conn), out.err
	case <-ctx.Done():
		return nil, transportErr("the server did not answer: %v", ctx.Err())
	}
}

func (p *pool) opened(ctx context.Context, id string, spec connectSpec, c mcpConn) *serverEntry {
	ent := &serverEntry{id: id, spec: spec, conn: c, status: statusConnected, createdAt: p.now()}
	p.refreshCaps(ctx, ent)
	ent.print = toolsFingerprint(ent.tools)
	ent.lastPing, ent.triedAt = p.now(), p.now()
	return ent
}

func (p *pool) connect(ctx context.Context, id string, spec connectSpec) (serverSnapshot, error) {
	return p.connectUnless(ctx, id, spec, nil)
}

// connectUnless opens a connection, unless what another caller did while this one waited is enough.
func (p *pool) connectUnless(ctx context.Context, id string, spec connectSpec, enough func(*serverEntry) bool) (serverSnapshot, error) {
	asked := p.now()
	done, err := p.turnOf(ctx, id)
	if err != nil {
		return serverSnapshot{ID: id, Status: statusError, Err: err.Error()}, classify(err)
	}
	defer done()

	// The old connection serves calls until the new entry replaces it, then closes once they end: closing it before
	// the dial failed every call made meanwhile with "client is closing".
	old := p.getEntry(id)
	failures := 0
	if old != nil {
		p.mu.RLock()
		failures = old.failures
		reuse := enough != nil && old.spec.AuthFP == spec.AuthFP && (enough(old) || old.status == statusError && old.triedAt.After(asked))
		snap := old.snapshot()
		p.mu.RUnlock()
		if reuse {
			if snap.Status != statusConnected {
				return snap, notConnected(id, old)
			}
			return snap, nil
		}
	}
	if old != nil && spec.AuthFP == "" && old.spec.auth != nil {
		old.spec.auth.Store(removed)
	}
	retireOld := func() {
		if old != nil && old.conn != nil {
			_ = old.conn.close()
		}
	}

	spec.changed = func() { p.toolsChanged(id) }
	if spec.AuthFP != "" && normTransport(spec.Transport) == "streamable_http" {
		spec.auth = &atomic.Pointer[string]{}
		header := spec.Headers["Authorization"]
		spec.auth.Store(&header)
	}
	c, err := p.dial(ctx, spec)
	if err != nil {
		ent := &serverEntry{id: id, spec: spec, status: statusError, errMsg: err.Error(), createdAt: p.now(), triedAt: p.now(), failures: failures + 1}
		if errors.Is(ctx.Err(), context.Canceled) {
			// The caller left: nothing is known of the server, and the next caller asks it.
			return ent.snapshot(), classify(err)
		}
		p.putEntry(ent)
		retireOld()
		return ent.snapshot(), classify(err)
	}
	ent := p.opened(ctx, id, spec, c)
	if !p.putEntry(ent) {
		_ = c.close()
		return serverSnapshot{ID: id, Status: statusDisconnected}, transportErr("the runtime is stopping")
	}
	retireOld()
	return ent.snapshot(), nil
}

func (p *pool) refreshCaps(ctx context.Context, ent *serverEntry) {
	tctx, cancel := context.WithTimeout(ctx, capTimeout)
	defer cancel()
	var wg sync.WaitGroup
	list := func(read func()) {
		wg.Add(1)
		go func() {
			defer safego.Recover("mcp.refreshCaps")
			defer wg.Done()
			read()
		}()
	}
	list(func() {
		if tools, err := ent.conn.listTools(tctx); err == nil || len(tools) > 0 {
			ent.tools = tools
			ent.toolsAt = p.now()
		}
	})
	list(func() {
		if res, err := ent.conn.listResources(tctx); err == nil || len(res) > 0 {
			ent.resources = res
		}
	})
	list(func() {
		if pr, err := ent.conn.listPrompts(tctx); err == nil || len(pr) > 0 {
			ent.prompts = pr
		}
	})
	wg.Wait()
}

func (p *pool) disconnect(ctx context.Context, id string) serverSnapshot {
	if done, err := p.turnOf(ctx, id); err == nil {
		defer done()
	}
	p.mu.Lock()
	ent := p.entries[id]
	delete(p.entries, id)
	p.mu.Unlock()
	if ent != nil && ent.conn != nil {
		_ = ent.conn.close()
	}
	return serverSnapshot{ID: id, Status: statusDisconnected}
}

// reconnect opens the connection again, whatever its state.
func (p *pool) reconnect(ctx context.Context, id string) (serverSnapshot, error) {
	return p.redial(ctx, id, nil)
}

// reconnectFrom opens the connection again after it failed a call, unless another caller did so meanwhile.
func (p *pool) reconnectFrom(ctx context.Context, id string, used mcpConn) (serverSnapshot, error) {
	asked := p.now()
	return p.redial(ctx, id, func(e *serverEntry) bool {
		if e.status == statusConnected && e.conn != nil {
			return e.conn != used
		}
		return e.triedAt.After(asked)
	})
}

func (p *pool) redial(ctx context.Context, id string, enough func(*serverEntry) bool) (serverSnapshot, error) {
	done, err := p.turnOf(ctx, id)
	if err != nil {
		return serverSnapshot{ID: id, Status: statusError, Err: err.Error()}, classify(err)
	}
	defer done()
	old := p.getEntry(id)
	if old == nil {
		return serverSnapshot{ID: id, Status: statusError, Err: "unknown server"}, transportErr("server not found: %s", serverName(id))
	}
	if enough != nil {
		p.mu.RLock()
		reuse, snap := enough(old), old.snapshot()
		p.mu.RUnlock()
		if reuse {
			if snap.Status != statusConnected {
				return snap, notConnected(id, old)
			}
			return snap, nil
		}
	}
	var lastErr error
	for attempt := 0; attempt <= p.maxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(p.backoff(attempt)):
			}
			if ctx.Err() != nil {
				break
			}
		}
		p.mu.RLock()
		spec := old.spec
		p.mu.RUnlock()
		c, err := p.dial(ctx, spec)
		if err != nil {
			lastErr = classify(err)
			if te, ok := lastErr.(*MCPTransportError); ok && !te.Retryable {
				break
			}
			continue
		}
		ent := p.opened(ctx, id, spec, c)
		p.mu.RLock()
		changed := ent.print != old.print
		ent.usedAt.Store(old.usedAt.Load())
		onChange := p.onChange
		p.mu.RUnlock()
		if !p.putEntry(ent) {
			_ = c.close()
			return serverSnapshot{ID: id, Status: statusDisconnected}, transportErr("the runtime is stopping")
		}
		if old.conn != nil {
			_ = old.conn.close()
		}
		if changed && onChange != nil {
			onChange(spec.owner)
		}
		return ent.snapshot(), nil
	}
	if lastErr == nil {
		lastErr = classify(ctx.Err())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	old.status = statusError
	old.errMsg = lastErr.Error()
	old.failures++
	old.triedAt = p.now()
	return old.snapshot(), lastErr
}

// heal opens a failed connection again in the background, less and less often, for as long as its user is there. The
// turns meanwhile go on without its tools, and are told when they are back.
func (p *pool) heal(id string) {
	p.mu.Lock()
	e := p.entries[id]
	start := e != nil && e.status == statusError && !p.healing[id] && !p.stopped
	if start {
		p.healing[id] = true
	}
	stop := p.stop
	p.mu.Unlock()
	if !start {
		return
	}
	safego.Go("mcp.heal", func() {
		defer func() {
			p.mu.Lock()
			delete(p.healing, id)
			p.mu.Unlock()
		}()
		for {
			wait, wanted := p.nextTry(id)
			if !wanted {
				return
			}
			select {
			case <-time.After(wait):
			case <-stop:
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
			_, err := p.reconnectFrom(ctx, id, nil)
			cancel()
			if te, ok := err.(*MCPTransportError); err == nil || (ok && !te.Retryable) {
				return
			}
		}
	})
}

// nextTry is how long to wait before a failed connection is opened again, and whether anyone still wants it.
func (p *pool) nextTry(id string) (time.Duration, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	e := p.entries[id]
	if e == nil || e.status != statusError || (openedOnDemand(id) && p.now().Sub(e.lastUsed()) > healWhileUsed) {
		return 0, false
	}
	if e.failures == 0 {
		return 0, true
	}
	return e.triedAt.Add(p.backoff(min(e.failures, 10))).Sub(p.now()), true
}

// failed marks the connection a call was lost on, and opens it again in the background.
func (p *pool) failed(id string, used mcpConn, why error) {
	p.mu.Lock()
	if e := p.entries[id]; e != nil && e.conn == used && e.status == statusConnected {
		e.status, e.errMsg, e.triedAt = statusError, why.Error(), time.Time{}
	}
	p.mu.Unlock()
	p.heal(id)
}

// renewed gives an open connection the user's new token. It reports false when the connection has to be opened again:
// a local process has the token in its environment, and a server with sessions may tie one to the token it began with.
func (p *pool) renewed(id string, spec connectSpec) bool {
	p.mu.Lock()
	e := p.entries[id]
	if e == nil || e.status != statusConnected || e.spec.auth == nil || !sessionless(e.conn) {
		p.mu.Unlock()
		return false
	}
	header := spec.Headers["Authorization"]
	e.spec.auth.Store(&header)
	e.spec.Headers, e.spec.AuthFP = spec.Headers, spec.AuthFP
	old := p.now().Sub(e.toolsAt) >= relistOnRenewal
	p.mu.Unlock()
	if old {
		p.toolsChanged(id)
	}
	return true
}

// state says what a caller with this token finds under a key.
type entryState struct{ known, connected, sameToken, listDue bool }

func (p *pool) state(id, authFP string) entryState {
	p.mu.RLock()
	defer p.mu.RUnlock()
	e := p.entries[id]
	if e == nil {
		return entryState{}
	}
	return entryState{
		known: true, connected: e.status == statusConnected, sameToken: e.spec.AuthFP == authFP,
		listDue: p.now().Sub(e.toolsAt) >= toolsRefreshEvery,
	}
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

func (e *serverEntry) live() (liveServer, bool) {
	return liveServer{
		id: e.id, tools: e.tools,
		hasPrompts: len(e.prompts) > 0, hasResources: len(e.resources) > 0,
	}, e.status == statusConnected || len(e.tools) > 0
}

func (p *pool) live() []liveServer {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]liveServer, 0, len(p.entries))
	for _, e := range p.entries {
		if srv, up := e.live(); up {
			out = append(out, srv)
		}
	}
	return out
}

func (p *pool) liveOf(id string) (liveServer, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	e := p.entries[id]
	if e == nil {
		return liveServer{}, false
	}
	return e.live()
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
	p.mu.Lock()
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
	var gone *serverEntry
	if count >= max && oldestID != "" {
		gone = p.entries[oldestID]
		delete(p.entries, oldestID)
	}
	p.mu.Unlock()
	if gone != nil && gone.conn != nil {
		_ = gone.conn.close()
	}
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

// followed says whether a connection is checked in the background. One that a user opened on a remote server is left
// alone until they come back: a thousand users who left would otherwise cost their server a thousand requests a
// minute. A local process is checked at no cost.
func (e *serverEntry) followed(since time.Time) bool {
	return !openedOnDemand(e.id) || normTransport(e.spec.Transport) == "stdio" || e.lastUsed().After(since)
}

// inParallel runs check for each id, a bounded number at once.
func inParallel(ids []string, check func(id string)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, checksAtOnce)
	for _, id := range ids {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer safego.Recover("mcp.check")
			defer func() { <-slots; wg.Done() }()
			check(id)
		}()
	}
	wg.Wait()
}

// healthCheck pings the connections in use and returns those to open again.
func (p *pool) healthCheck(ctx context.Context) []string {
	var failed, ids []string
	p.mu.RLock()
	for id, e := range p.entries {
		switch {
		case e.conn == nil || e.status == statusError:
			if e.followed(e.triedAt) {
				failed = append(failed, id)
			}
		case e.followed(e.lastPing):
			ids = append(ids, id)
		}
	}
	p.mu.RUnlock()

	var mu sync.Mutex
	inParallel(ids, func(id string) {
		ent := p.getEntry(id)
		if ent == nil || ctx.Err() != nil {
			return
		}
		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := ent.conn.ping(pctx)
		cancel()
		if err != nil && ctx.Err() != nil {
			return // the check ran out of time: it says nothing of the server
		}
		p.mu.Lock()
		if err != nil {
			ent.status = statusError
			ent.errMsg = err.Error()
		} else {
			ent.lastPing = p.now()
		}
		p.mu.Unlock()
		if err != nil {
			mu.Lock()
			failed = append(failed, id)
			mu.Unlock()
		}
	})
	return failed
}

func (p *pool) refreshTools(ctx context.Context, every time.Duration) bool {
	p.mu.RLock()
	due := make([]string, 0, len(p.entries))
	for id, e := range p.entries {
		if e.conn != nil && e.status == statusConnected && p.now().Sub(e.toolsAt) >= every && e.followed(e.toolsAt) {
			due = append(due, id)
		}
	}
	p.mu.RUnlock()
	var changed atomic.Bool
	inParallel(due, func(id string) {
		if ctx.Err() == nil && p.relist(id) {
			changed.Store(true)
		}
	})
	return changed.Load()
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
	p.mu.Lock()
	if !p.stopped {
		p.stopped = true
		close(p.stop)
	}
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
