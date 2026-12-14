package server

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/config"
)

// End-to-end-ish tests of the inter-agent messaging router against a REAL
// sessionstore.Bus and a real (in-memory) correlation DB, exercising the
// adversarial cases: cross-workspace refusal (both directions), unknown target,
// idle target, hop-budget exhaustion, bad/foreign reply, plus the happy
// round-trip to a running session.

func newAgentMsgTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := gdb.AutoMigrate(&models.AgentMsgCorrelation{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	paths := sessionstore.NewPaths(t.TempDir())
	flusher, err := sessionstore.NewDiskFlusher(sessionstore.DiskFlusherConfig{
		Paths: paths, NumShards: 2, QueueCapPerShard: 4096,
		BatchMax: 100, FlushInterval: time.Millisecond, Fsync: false,
	})
	if err != nil {
		t.Fatalf("flusher: %v", err)
	}
	if err := flusher.Start(); err != nil {
		t.Fatalf("flusher start: %v", err)
	}
	bus, err := sessionstore.NewBus(sessionstore.BusConfig{
		Paths: paths, Flusher: flusher,
		EvictionInterval: time.Hour, StateIdleEvictAfter: time.Hour,
	})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	if err := bus.Start(context.Background()); err != nil {
		t.Fatalf("bus start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		bus.Stop(ctx)
		flusher.Stop(ctx)
	})

	cfg := config.Defaults()
	return &Daemon{
		cfg:           &cfg,
		sessionStore:  bus,
		sessionPaths:  paths,
		sessionRunner: newSessionRunner(func(context.Context, harness.TurnInput) error { return nil }, 0, slog.Default()),
		gdb:           gdb,
		logger:        slog.Default(),
	}
}

// mkSession makes a session exist and be owned by `owner` (app `app`), by
// appending a first user message, then waits for the projection to reflect it.
func mkSession(t *testing.T, d *Daemon, sid, owner, app string) {
	t.Helper()
	if _, err := d.sessionStore.AppendDurable(context.Background(), sessionstore.Event{
		Type:      sessionstore.EventUserMessage,
		SessionID: sid,
		AppID:     app,
		UserID:    owner,
		Message:   &sessionstore.MessagePayload{Role: "user", Content: "seed"},
	}); err != nil {
		t.Fatalf("seed session %s: %v", sid, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if o, a, err := d.sessionOwnerApp(sid); err == nil && o == owner && a == app {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("session %s never projected owner=%s app=%s", sid, owner, app)
}

func markRunning(t *testing.T, d *Daemon, sid string) {
	t.Helper()
	d.sessionRunner.registerCancel(sid, func(error) {})
	if !d.sessionRunner.IsRunning(sid) {
		t.Fatalf("session %s should be running", sid)
	}
}

func countCorrelations(t *testing.T, d *Daemon) int64 {
	t.Helper()
	var n int64
	if err := d.gdb.Model(&models.AgentMsgCorrelation{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// The security-critical case: an agent in one workspace must NEVER reach a
// session owned by another workspace, and no correlation may be recorded.
func TestAskAgent_CrossWorkspaceRefused(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	mkSession(t, d, "sessB", "userB", "appB")
	markRunning(t, d, "sessB")

	_, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{app: "appB", agent: "main", session: "sessB"}, "secret question", 0, false)
	if err == nil {
		t.Fatal("expected refusal across workspaces, got nil error")
	}
	if status != "denied" {
		t.Fatalf("status = %q, want denied", status)
	}
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("a refused ask must record NO correlation, got %d", n)
	}
}

func TestAskAgent_UnknownTarget(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	if _, _, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{session: "does-not-exist"}, "q", 0, false); err == nil {
		t.Fatal("expected error for unknown target session")
	}
}

// Targeting a specific IDLE session delivers the message and wakes the session
// (status "woken"); a correlation is recorded so the reply routes back.
func TestAskAgent_IdleTargetWoken(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	mkSession(t, d, "sessB", "userA", "appA") // same owner, NOT running
	_, status, sid, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{session: "sessB"}, "q", 0, false)
	if err != nil || status != "woken" || sid != "sessB" {
		t.Fatalf("idle target: status=%q sid=%q err=%v, want woken/sessB", status, sid, err)
	}
	if n := countCorrelations(t, d); n != 1 {
		t.Fatalf("want 1 correlation after waking idle target, got %d", n)
	}
}

func TestAskAgent_HopBudgetExhausted(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	mkSession(t, d, "sessB", "userA", "appA")
	markRunning(t, d, "sessB")
	_, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{session: "sessB"}, "q", 1, false) // hops=1 → exhausted
	if err == nil || status != "hops_exhausted" {
		t.Fatalf("hop budget: status=%q err=%v, want hops_exhausted + error", status, err)
	}
}

// A chain of asks between two agents shrinks the budget at every hop, so A and
// B can never relaunch each other forever.
func TestAskAgent_ChainShrinksAtEveryHop(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	d.cfg.Runtime.AgentMessageMaxHops = 3
	mkSession(t, d, "sessA", "userA", "appA")
	mkSession(t, d, "sessB", "userA", "appB")
	markRunning(t, d, "sessA")
	markRunning(t, d, "sessB")
	ask := func(from, to string) (string, error) {
		_, status, _, err := d.AskAgent(context.Background(), "userA", map[string]string{"sessA": "appA", "sessB": "appB"}[from], "main", from, "",
			agentMsgTarget{session: to}, "q", 0, false)
		return status, err
	}
	if status, err := ask("sessA", "sessB"); err != nil || status != "delivered" {
		t.Fatalf("A asks B: %q %v", status, err)
	}
	if status, err := ask("sessB", "sessA"); err != nil || status != "delivered" {
		t.Fatalf("B asks A back: %q %v", status, err)
	}
	if status, err := ask("sessA", "sessB"); err == nil || status != "hops_exhausted" {
		t.Fatalf("the third hop of a 3-hop budget is refused, got %q %v", status, err)
	}
}

// Happy ask: same workspace, target running → delivered, correlation recorded,
// and an inject actually queued on the target session.
func TestAskAgent_DeliveredToRunningSession(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	mkSession(t, d, "sessB", "userA", "appA")
	markRunning(t, d, "sessB")

	msgID, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "coordinator", "sessA", "",
		agentMsgTarget{app: "appA", agent: "specialist", session: "sessB"}, "what is the ETA?", 0, false)
	if err != nil || status != "delivered" || msgID == "" {
		t.Fatalf("ask: msgID=%q status=%q err=%v, want delivered", msgID, status, err)
	}
	if n := countCorrelations(t, d); n != 1 {
		t.Fatalf("want 1 correlation, got %d", n)
	}
	// the target session must have received a queued inject
	st, err := d.sessionStore.State("sessB")
	if err != nil {
		t.Fatalf("state sessB: %v", err)
	}
	st.RLock()
	q := len(st.Queue)
	st.RUnlock()
	if q == 0 {
		t.Fatal("target session got no queued inject")
	}
}

// Launching a new session requires an app_id to launch into.
func TestAskAgent_NewSessionRequiresApp(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	if _, _, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{}, "build a site", 0, true); err == nil {
		t.Fatal("new_session without app_id must error")
	}
}

// The launch path is gated on the app being runnable for the principal (the
// workspace fence); with no app manager wired it fails closed as launch_failed,
// never silently. Full launch is validated live (needs the full daemon).
func TestAskAgent_NewSessionLaunchGated(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	_, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{app: "appZ"}, "build a site", 0, true)
	if err == nil || status != "launch_failed" {
		t.Fatalf("launch gate: status=%q err=%v, want launch_failed", status, err)
	}
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("no correlation on failed launch, got %d", n)
	}
}

// CheckAgent reports pending while a correlation is open, running when its
// target session has a live turn, and answered once the correlation is gone.
func TestCheckAgent_StatusLifecycle(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessO", "userA", "appA") // origin
	if err := d.gdb.Create(&models.AgentMsgCorrelation{
		MessageID: "mc", Principal: "userA", OriginApp: "appA", OriginAgent: "coordinator",
		OriginSession: "sessO", TargetSession: "sessT", TargetApp: "appB", Hops: 5, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	// target idle → pending
	if st, _, _ := d.CheckAgent(context.Background(), "userA", "mc"); st != "pending" {
		t.Fatalf("want pending, got %q", st)
	}
	// target running → running
	mkSession(t, d, "sessT", "userA", "appB")
	markRunning(t, d, "sessT")
	if st, _, _ := d.CheckAgent(context.Background(), "userA", "mc"); st != "running" {
		t.Fatalf("want running, got %q", st)
	}
	// cross-workspace check refused
	if _, _, err := d.CheckAgent(context.Background(), "userB", "mc"); err == nil {
		t.Fatal("cross-workspace check must be refused")
	}
	// correlation gone → answered
	d.gdb.Delete(&models.AgentMsgCorrelation{}, "message_id = ?", "mc")
	if st, _, _ := d.CheckAgent(context.Background(), "userA", "mc"); st != "answered" {
		t.Fatalf("want answered, got %q", st)
	}
}

// When a target session ends in ERROR before replying, the asker is auto-notified
// (failure) and the one-shot correlation is consumed.
func TestOnSessionTurnEnded_ReportsFailure(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessO", "userA", "appA") // origin (idle)
	if err := d.gdb.Create(&models.AgentMsgCorrelation{
		MessageID: "mf", Principal: "userA", OriginApp: "appA", OriginAgent: "coordinator",
		OriginSession: "sessO", TargetSession: "sessT", TargetApp: "appB", Hops: 5, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	// an errored end resolves it (failure reported to the asker)
	d.onSessionTurnEnded("sessT", "appB", "userA", "", fmt.Errorf("model exploded"))
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("errored end must consume the correlation, got %d", n)
	}
}

// When a target session ends CLEANLY but never called reply, the asker still
// gets a completion reply (synthesized from the agent's work) and the
// correlation is consumed — so the asker is never left hanging on a forgotten reply.
func TestOnSessionTurnEnded_SuccessWithoutReply(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessO", "userA", "appA") // origin (idle)
	mkSession(t, d, "sessT", "userA", "appB") // target
	// give the target a final assistant message to hand back
	if _, err := d.sessionStore.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventAssistantMessage, SessionID: "sessT", AppID: "appB", UserID: "userA",
		Message: &sessionstore.MessagePayload{Role: "assistant", Content: "fichier créé"},
	}); err != nil {
		t.Fatalf("seed assistant msg: %v", err)
	}
	if err := d.gdb.Create(&models.AgentMsgCorrelation{
		MessageID: "ms", Principal: "userA", OriginApp: "appA", OriginAgent: "coordinator",
		OriginSession: "sessO", TargetSession: "sessT", TargetApp: "appB", Hops: 5, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	d.onSessionTurnEnded("sessT", "appB", "userA", "", nil) // clean, no reply
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("clean end without reply must resolve the correlation, got %d", n)
	}
}

// The GC sweep times out correlations older than the TTL (notifying the asker)
// and leaves fresh ones untouched.
func TestSweepAgentMsgCorrelations_TimesOutOld(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessO", "userA", "appA")
	// stale: created well before the TTL cutoff
	if err := d.gdb.Create(&models.AgentMsgCorrelation{
		MessageID: "old", Principal: "userA", OriginApp: "appA", OriginAgent: "coordinator",
		OriginSession: "sessO", TargetSession: "sessGone", TargetApp: "appB",
		Hops: 5, CreatedAt: time.Now().UTC().Add(-2 * d.agentMsgTimeout()),
	}).Error; err != nil {
		t.Fatalf("seed old: %v", err)
	}
	// fresh: just created, must survive
	if err := d.gdb.Create(&models.AgentMsgCorrelation{
		MessageID: "new", Principal: "userA", OriginApp: "appA", OriginAgent: "coordinator",
		OriginSession: "sessO", TargetSession: "sessLive", TargetApp: "appB",
		Hops: 5, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed new: %v", err)
	}
	d.sweepAgentMsgCorrelations(context.Background())
	var stillOld, stillNew int64
	d.gdb.Model(&models.AgentMsgCorrelation{}).Where("message_id = ?", "old").Count(&stillOld)
	d.gdb.Model(&models.AgentMsgCorrelation{}).Where("message_id = ?", "new").Count(&stillNew)
	if stillOld != 0 {
		t.Fatal("stale correlation must be swept")
	}
	if stillNew != 1 {
		t.Fatal("fresh correlation must survive the sweep")
	}
}

// msgManifestStub implements just GetManifest (the only method messagingAllows
// uses); the embedded nil interface panics if anything else is called, catching
// accidental extra dependencies.
type msgManifestStub struct {
	appmgr.Manager
	defs map[string]*schema.AppDefinition
}

func (s msgManifestStub) GetManifest(_ context.Context, appID string) (*schema.AppDefinition, error) {
	if d, ok := s.defs[appID]; ok {
		return d, nil
	}
	return nil, fmt.Errorf("no manifest for %q", appID)
}

// Governance: an app declaring messaging.allowed_targets may only address the
// listed apps; an absent/empty list stays permissive (workspace-bounded).
func TestMessagingAllows_Allowlist(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	d.appMgr = msgManifestStub{defs: map[string]*schema.AppDefinition{
		"restricted": {Messaging: &schema.MessagingBlock{AllowedTargets: []string{"code"}}},
		"open":       {}, // no messaging block → permissive
	}}
	ctx := context.Background()
	if !d.messagingAllows(ctx, "restricted", "code") {
		t.Fatal("restricted→code should be allowed (listed)")
	}
	if d.messagingAllows(ctx, "restricted", "slides") {
		t.Fatal("restricted→slides must be denied (not listed)")
	}
	if !d.messagingAllows(ctx, "open", "anything") {
		t.Fatal("open→anything should be allowed (no allowlist = permissive)")
	}
	if !d.messagingAllows(ctx, "restricted", "restricted") {
		t.Fatal("self-message always allowed")
	}
}

// An agent must not be able to ask_agent its own session (a trivial self-loop).
func TestAskAgent_SelfAddressRefused(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	markRunning(t, d, "sessA")
	_, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{session: "sessA"}, "q", 0, false)
	if err == nil || status != "self" {
		t.Fatalf("self-address: status=%q err=%v, want self + error", status, err)
	}
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("self-address must record no correlation, got %d", n)
	}
}

// A one-shot correlation cannot be answered twice: the second reply is refused.
func TestReply_DoubleReplyRefused(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	if err := d.gdb.Create(&models.AgentMsgCorrelation{
		MessageID: "m3", Principal: "userA", OriginApp: "appA", OriginAgent: "coordinator",
		OriginSession: "sessA", Hops: 5, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed correlation: %v", err)
	}
	if _, err := d.ReplyToAgent(context.Background(), "userA", "appA", "specialist", "m3", "first"); err != nil {
		t.Fatalf("first reply should succeed: %v", err)
	}
	if _, err := d.ReplyToAgent(context.Background(), "userA", "appA", "specialist", "m3", "second"); err == nil {
		t.Fatal("second reply to a consumed correlation must be refused")
	}
}

// Address by app_id (no session_id): resolves to that app's running session in
// the same workspace and delivers.
func TestAskAgent_ResolvesByAppID(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA") // caller
	mkSession(t, d, "sessB", "userA", "appB") // target app, running
	markRunning(t, d, "sessA")
	markRunning(t, d, "sessB")

	msgID, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "coordinator", "sessA", "",
		agentMsgTarget{app: "appB"}, "ping", 0, false) // no session_id
	if err != nil || status != "delivered" || msgID == "" {
		t.Fatalf("resolve by app_id: msgID=%q status=%q err=%v, want delivered", msgID, status, err)
	}
}

// Address by app_id with no running session of that app → honest no_session,
// nothing delivered, no correlation.
func TestAskAgent_ByAppID_NoRunningSession(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	mkSession(t, d, "sessB", "userA", "appB") // exists but NOT running
	markRunning(t, d, "sessA")
	_, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{app: "appB"}, "ping", 0, false)
	if err == nil || status != "no_session" {
		t.Fatalf("no running session: status=%q err=%v, want no_session + error", status, err)
	}
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("no correlation when unresolved, got %d", n)
	}
}

// Resolution must NEVER pick the caller's own session (no accidental self-loop),
// even if it is the only running session of the addressed app.
func TestAskAgent_ByAppID_SkipsOwnSession(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA") // caller, and the only running session of appA
	markRunning(t, d, "sessA")
	_, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{app: "appA"}, "ping", 0, false)
	if err == nil || status != "no_session" {
		t.Fatalf("must not resolve to own session: status=%q err=%v, want no_session", status, err)
	}
}

// Cross-workspace isolation via address-by-name: a running session owned by
// another workspace must NOT be resolvable.
func TestAskAgent_ByAppID_CrossWorkspaceNotResolved(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA") // caller (userA)
	mkSession(t, d, "sessB", "userB", "appB") // appB running, but owned by userB
	markRunning(t, d, "sessA")
	markRunning(t, d, "sessB")
	_, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "main", "sessA", "",
		agentMsgTarget{app: "appB"}, "leak?", 0, false)
	if err == nil || status != "no_session" {
		t.Fatalf("cross-workspace resolve: status=%q err=%v, want no_session (B belongs to userB)", status, err)
	}
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("no correlation on cross-workspace, got %d", n)
	}
}

// The delivered inter-agent message must carry the AgentAuthor in the target
// session's transcript Extra — that is what lets the client render it as a
// distinct agent-to-agent exchange (and seeds the future multi-agent thread).
func TestAskAgent_CarriesAuthorMetadata(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	mkSession(t, d, "sessB", "userA", "appA")
	markRunning(t, d, "sessB")

	msgID, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "coordinator", "sessA", "",
		agentMsgTarget{app: "appA", agent: "specialist", session: "sessB"}, "eta?", 0, false)
	if err != nil || status != "delivered" {
		t.Fatalf("ask: status=%q err=%v", status, err)
	}
	// the queued inject on sessB must carry the author with the right message_id
	st, err := d.sessionStore.State("sessB")
	if err != nil {
		t.Fatalf("state: %v", err)
	}
	st.RLock()
	defer st.RUnlock()
	var found *sessionstore.AgentAuthor
	for i := range st.Queue {
		if st.Queue[i].Author != nil {
			found = st.Queue[i].Author
		}
	}
	if found == nil {
		t.Fatal("queued inject carries no AgentAuthor")
	}
	if found.MessageID != msgID {
		t.Fatalf("author message_id=%q, want %q", found.MessageID, msgID)
	}
	if found.Kind != "agent_message" || found.Handle != "@appA/coordinator" {
		t.Fatalf("author kind=%q handle=%q, want agent_message / @appA/coordinator", found.Kind, found.Handle)
	}
}

func TestReply_UnknownMessageID(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	if _, err := d.ReplyToAgent(context.Background(), "userA", "appA", "main", "nope", "answer"); err == nil {
		t.Fatal("expected error replying to unknown message_id")
	}
}

// A reply may only come from the SAME principal that asked; a foreign replier is
// refused and the pending correlation is left intact.
func TestReply_CrossWorkspaceRefused(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	if err := d.gdb.Create(&models.AgentMsgCorrelation{
		MessageID: "m1", Principal: "userA", OriginApp: "appA", OriginAgent: "coordinator",
		OriginSession: "sessA", Hops: 5, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed correlation: %v", err)
	}
	status, err := d.ReplyToAgent(context.Background(), "userB", "appB", "main", "m1", "leak")
	if err == nil || status != "denied" {
		t.Fatalf("foreign reply: status=%q err=%v, want denied", status, err)
	}
	if n := countCorrelations(t, d); n != 1 {
		t.Fatalf("refused reply must NOT consume the correlation, got %d", n)
	}
}

// Happy reply to an idle origin: appended durably, one-shot correlation removed.
func TestReply_ToIdleOriginPending(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA") // origin, idle
	if err := d.gdb.Create(&models.AgentMsgCorrelation{
		MessageID: "m2", Principal: "userA", OriginApp: "appA", OriginAgent: "coordinator",
		OriginSession: "sessA", Hops: 5, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatalf("seed correlation: %v", err)
	}
	status, err := d.ReplyToAgent(context.Background(), "userA", "appA", "specialist", "m2", "ETA is 5min")
	if err != nil || status != "delivered" {
		t.Fatalf("reply idle: status=%q err=%v, want delivered (asker woken)", status, err)
	}
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("correlation must be consumed (one-shot), got %d", n)
	}
}

// Full round-trip: A (running) asks B (running); B replies with the message_id;
// A receives it and the correlation is consumed.
func TestAgentMsg_FullRoundTrip(t *testing.T) {
	d := newAgentMsgTestDaemon(t)
	mkSession(t, d, "sessA", "userA", "appA")
	mkSession(t, d, "sessB", "userA", "appA")
	markRunning(t, d, "sessA")
	markRunning(t, d, "sessB")

	msgID, status, _, err := d.AskAgent(context.Background(), "userA", "appA", "coordinator", "sessA", "",
		agentMsgTarget{app: "appA", agent: "specialist", session: "sessB"}, "status?", 0, false)
	if err != nil || status != "delivered" {
		t.Fatalf("ask: status=%q err=%v", status, err)
	}
	rstatus, rerr := d.ReplyToAgent(context.Background(), "userA", "appA", "specialist", msgID, "done")
	if rerr != nil || rstatus != "delivered" {
		t.Fatalf("reply: status=%q err=%v, want delivered (origin running)", rstatus, rerr)
	}
	if n := countCorrelations(t, d); n != 0 {
		t.Fatalf("round-trip must consume the correlation, got %d", n)
	}
}
