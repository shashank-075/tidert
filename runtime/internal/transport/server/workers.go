package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unique"

	llmbifrost "github.com/tidert/tidert/runtime/internal/infrastructure/llm/bifrost"

	"net/http"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/docextract"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/gateway"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/proxy"
	"github.com/tidert/tidert/runtime/internal/infrastructure/ocr"
	"github.com/tidert/tidert/runtime/internal/infrastructure/worker"
	"github.com/tidert/tidert/runtime/internal/platform/config"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

func (d *Daemon) startWorkers(ctx context.Context) {
	emb := &d.cfg.Workers.Embeddings
	switch {
	case emb.Disabled:
		emb.Count = 0
		if knowledgeBackend(d.cfg) != nil {
			d.logger.Warn("daemon: workers.embeddings.disabled is set while a knowledge base is configured; documents cannot be embedded")
		}
	case emb.Count == 0:
		emb.Count = 1
	}
	if d.cfg.Workers.LLM.Count > 0 {
		if err := d.startLLMWorker(ctx); err != nil {
			d.logger.Error("daemon: LLM worker setup failed; LLM calls disabled",
				slog.String("err", err.Error()))
		}
	}
	if d.cfg.Workers.Embeddings.Count > 0 {
		if err := d.startEmbeddingsWorker(ctx); err != nil {
			d.logger.Warn("daemon: embeddings worker unavailable; tool search ranks by keywords and knowledge bases cannot embed. Set workers.embeddings.disabled: true to silence this",
				slog.String("err", err.Error()))
		}
	}
	d.startTokenCounting()
	d.startOCR()
	d.startServiceGateway()
}

func (d *Daemon) startOCR() {
	c := d.cfg.Workers.OCR
	be, err := ocr.New(ocr.Config{
		Backend:   c.Backend,
		Model:     c.Model,
		Endpoint:  c.Endpoint,
		APIKey:    c.APIKey,
		Languages: c.Languages,
		MaxPages:  c.MaxPages,
		Timeout:   c.Timeout,
		Headers:   c.Headers,
	})
	if err != nil {
		d.logger.Error("daemon: OCR backend config invalid; scanned-document OCR disabled",
			slog.String("err", err.Error()))
		return
	}
	if be == nil {
		return
	}
	docextract.SetOCR(be)
	name := strings.ToLower(strings.TrimSpace(c.Backend))
	if name == "" || name == "auto" {
		name = "local (auto)"
	}
	d.logger.Info("daemon: OCR backend enabled for scanned documents", slog.String("backend", name))
}

func (d *Daemon) startServiceGateway() {
	secret, err := randomSecret()
	if err != nil {
		d.logger.Error("daemon: service gateway secret gen failed", slog.String("err", err.Error()))
		return
	}
	var embed gateway.EmbedFunc
	var rerank gateway.RerankFunc
	if d.embeddingsClient != nil {
		embed, rerank = d.embeddingsClient.EmbedRaw, d.embeddingsClient.RerankRaw
	}
	srv, err := gateway.Start(secret, embed, rerank, gateway.Calls{
		ToolsChanged: func(c gateway.ToolsChanged) { d.mcpCatalog.toolsChanged(c.AppID, c.UserID) },
		ToolProgress: func(p gateway.ToolProgress) {
			d.showToolProgress(p.SessionID, p.AppID, p.UserID, p.CallID, p.Tool, p.Progress)
		},
	})
	if err != nil {
		d.logger.Error("daemon: service gateway start failed; worker-hosted modules lose embeddings",
			slog.String("err", err.Error()))
		return
	}
	d.serviceGateway = srv
	d.gatewayAddr = srv.Addr()
	d.gatewaySecret = secret
	d.logger.Info("daemon: service gateway up", slog.String("addr", d.gatewayAddr))
}

type daemonEmbedder struct{ d *Daemon }

func (e daemonEmbedder) EmbedModel(ctx context.Context, model, role string, texts []string) ([][]float32, int, error) {
	if e.d.embeddingsClient == nil {
		return nil, 0, fmt.Errorf("embeddings unavailable")
	}
	vecs, dim, err := e.d.embeddingsClient.EmbedModel(ctx, model, role, texts)
	if err != nil {
		return nil, 0, err
	}
	out := make([][]float32, len(vecs))
	for i, v := range vecs {
		out[i] = []float32(v)
	}
	return out, dim, nil
}

type daemonReranker struct{ d *Daemon }

func (r daemonReranker) Rerank(ctx context.Context, model, query string, docs []string) ([]float32, error) {
	if r.d.embeddingsClient == nil {
		return nil, fmt.Errorf("reranker unavailable")
	}
	return r.d.embeddingsClient.Rerank(ctx, model, query, docs)
}

func randomSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (d *Daemon) spawnPoolAsync(ctx context.Context, spec worker.Spec, onReady func()) {
	go func() {
		defer safego.Recover("server.spawnPoolAsync")
		if err := d.workerMgr.Spawn(ctx, spec); err != nil {
			d.logger.Error("daemon: worker pool spawn failed in background; calls needing it fail until it recovers",
				slog.String("kind", string(spec.Kind)),
				slog.String("err", err.Error()))
			return
		}
		if onReady != nil {
			onReady()
		}
	}()
}

func (d *Daemon) startEmbeddingsWorker(ctx context.Context) error {
	cfg := d.cfg.Workers.Embeddings
	binary, err := resolveWorkerBinary(cfg.BinaryPath, "tide-worker-embeddings")
	if err != nil {
		return fmt.Errorf("locate binary: %w", err)
	}

	toolModel := cfg.ToolSearchModel
	if toolModel == "" {
		toolModel = embeddings.ToolSearchModel
	}
	env := map[string]string{"TIDE_EMBED_PRELOAD": toolModel}
	if cfg.Backend != "" {
		env["TIDE_EMBED_BACKEND"] = cfg.Backend
	}
	if cfg.ModelDir != "" {
		env["TIDE_EMBED_MODEL_DIR"] = cfg.ModelDir
	}
	if cfg.ModelsDir != "" {
		env["TIDE_EMBED_MODELS_DIR"] = cfg.ModelsDir
	}
	if cfg.Quantized {
		env["TIDE_EMBED_QUANTIZED"] = "1"
	}
	if cfg.Device != "" {
		env["TIDE_EMBED_DEVICE"] = cfg.Device
	}

	client := embeddings.NewClient(d.workerMgr)
	if cfg.ClientTimeout > 0 {
		client = client.WithTimeout(cfg.ClientTimeout)
	}
	d.embeddingsClient = client

	d.spawnPoolAsync(ctx, worker.Spec{
		Kind:         embeddings.Kind,
		Binary:       binary,
		Count:        cfg.Count,
		Env:          env,
		StartTimeout: cfg.StartTimeout,
		StopTimeout:  cfg.StopTimeout,
		BackoffMin:   cfg.BackoffMin,
		BackoffMax:   cfg.BackoffMax,
		MaxFailures:  cfg.MaxFailures,
		HealthEvery:  cfg.HealthEvery,
	}, func() {
		d.logger.Info("daemon: embeddings worker pool ready",
			slog.Int("count", cfg.Count),
			slog.String("binary", binary),
			slog.String("backend", cfg.Backend))
	})
	return nil
}

// startTokenCounting starts the background count of the sessions' messages. The process counts by itself; only a model
// without a public tokenizer asks its provider.
func (d *Daemon) startTokenCounting() {
	client := &http.Client{Timeout: 10 * time.Second}
	counter := &hybridCounter{
		anthropic:        tokencount.NewAnthropicCounter(client),
		gemini:           tokencount.NewGeminiCounter(client),
		gateway:          tokencount.NewGatewayCounter(client),
		ollama:           tokencount.NewOllamaResolver(client),
		gatewayURL:       d.cfg.Workers.LLM.GatewayURL,
		gatewayRealModel: d.gatewayRealModelID,
		logger:           d.logger,
	}
	bg := contextsvc.NewBackground(counter, &contextViewSource{d: d}, d.onContextRecomputed).WithLogger(d.logger)
	countWorkers := d.cfg.Runtime.TokenCountWorkers
	if countWorkers <= 0 {
		countWorkers = 4
	}
	bg.Start(countWorkers)
	d.contextBG.Store(bg)
}

func (d *Daemon) touchContext(sessionID string) {
	if bg := d.contextBG.Load(); bg != nil {
		bg.Touch(sessionID)
	}
}

func (d *Daemon) settleContext(sessionID string) {
	d.emitMeasuredContext(sessionID)
	if bg := d.contextBG.Load(); bg != nil {
		bg.Touch(sessionID)
	}
}

func (d *Daemon) touchContextSync(sessionID string) {
	d.emitMeasuredContext(sessionID)
	if bg := d.contextBG.Load(); bg != nil {
		bg.Recompute(sessionID)
	}
}

func sameContextBreakdown(a, b *sessionstore.ContextBreakdown) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (d *Daemon) emitMeasuredContext(sessionID string) bool {
	if d == nil || d.sessionStore == nil || sessionID == "" {
		return false
	}
	em, ok := d.engine.(harness.ContextMeasurer)
	if !ok {
		return false
	}
	st, err := d.sessionStore.State(sessionID)
	if err != nil || st == nil {
		return false
	}
	snap := st.Snapshot()
	resBrain := d.sessionWindowBrain(snap)
	m, ok := em.MeasureContext(sessionID, resBrain.Model)
	if !ok || m.Total <= 0 {
		return false
	}
	breakdown := breakdownOf(m.Parts)
	persisted := persistedBreakdown(breakdown)
	gw := d.gatewayModelWindow(resBrain.Model)
	res := contextsvc.ResolveWithRuntimeAndGateway(snap, resBrain, 0, gw)
	if !res.WindowKnown && resBrain.Model != "" {
		d.warmModelWindowOnce(snap.UserID, resBrain.Model)
	}
	resThr := d.sessionCompactionThreshold(snap)
	pressure := res.Pressure
	available := res.Remaining
	if res.MaxTokens > 0 {
		pressure = float64(m.Total) / float64(res.MaxTokens)
		available = res.MaxTokens - m.Total
		if available < 0 {
			available = 0
		}
	}
	same := snap.ContextMeasured &&
		snap.ContextTokens == m.Total &&
		snap.ContextSystemTokens == m.System &&
		snap.ContextToolsTokens == m.Tools &&
		snap.ContextMessageTokens == m.Messages &&
		sameContextBreakdown(snap.ContextBreakdown, persisted)
	if same && d.contextTracker != nil {
		if prev, hasPrev := d.contextTracker.Get(sessionID); hasPrev {
			same = prev.Window == res.Window && prev.Limit == res.MaxTokens && prev.WindowKnown == res.WindowKnown
		}
	}
	if !same {
		_, _ = d.sessionStore.Append(context.Background(), sessionstore.Event{
			Type:      sessionstore.EventContextTokens,
			SessionID: sessionID,
			AppID:     snap.AppID,
			UserID:    snap.UserID,
			CtxTokens: &sessionstore.ContextTokensPayload{
				Measured:    true,
				Total:       m.Total,
				System:      m.System,
				Tools:       m.Tools,
				Messages:    m.Messages,
				Window:      res.Window,
				Limit:       res.MaxTokens,
				WindowKnown: res.WindowKnown,
				Source:      sessionstore.TokenSourceExact,
				Threshold:   resThr,
				CompactAt:   contextsvc.CompactionTriggerPoint(res.MaxTokens, resThr),
				Pressure:    pressure,
				Available:   available,
				Breakdown:   persisted,
			},
		})
		snap = st.Snapshot()
	}
	if d.contextTracker != nil {
		view := contextsvc.ViewFromSnapshotWithRuntimeAndGateway(snap, resBrain, 0, gw).
			WithExactTotal(m.Total, m.System, m.Tools, m.Messages).
			WithBreakdown(breakdown)
		d.contextTracker.Put(sessionID, view)
	}
	d.maybeTriggerCompaction(sessionID, snap.CompactionInflight, m.Total, res.WindowKnown, res.MaxTokens, resThr)
	return true
}

func (d *Daemon) preWarmContext(sessionID, appID string) {
	if eng, ok := d.engine.(harness.SessionPrewarmer); ok {
		eng.PreWarmSession(sessionID, appID)
	}
	d.touchContext(sessionID)
}

const warmWindowRetryAfter = time.Minute

// warmModelWindowOnce looks for a model's window in the background. The window is the model's, not the user's, and asking
// reads the user's credentials from the database: one try a minute for a model is enough, whoever its users are.
func (d *Daemon) warmModelWindowOnce(userID, model string) {
	now := time.Now()
	if last, tried := d.windowTried.Load(model); tried && now.Sub(last.(time.Time)) < warmWindowRetryAfter {
		return
	}
	d.windowTried.Store(model, now)
	safego.Go("server.warmModelWindowFor", func() { d.warmModelWindowFor(userID, model) })
}

func (d *Daemon) onContextRecomputed(r contextsvc.Result) {
	if r.SessionID == "" || r.Total <= 0 {
		return
	}
	st, err := d.sessionStore.State(r.SessionID)
	if err != nil || st == nil {
		return
	}
	snap := st.Snapshot()

	total, system, tools, messages := r.Total, r.System, r.Tools, r.Messages
	measured := false
	var breakdown *contextsvc.Breakdown
	if em, ok := d.engine.(harness.ContextMeasurer); ok {
		if m, ok := em.MeasureContext(r.SessionID, d.sessionWindowBrain(snap).Model); ok && m.Total > 0 {
			total, system, tools, messages, measured = m.Total, m.System, m.Tools, m.Messages, true
			breakdown = breakdownOf(m.Parts)
		}
	}
	if !measured && snap.ContextProviderTokens > total {
		total = snap.ContextProviderTokens
	}

	// Persist what was just counted, so these messages are never counted again.
	for _, c := range r.Counted {
		if c.Seq == 0 || c.Tokens <= 0 {
			continue
		}
		_, _ = d.sessionStore.Append(context.Background(), sessionstore.Event{
			Type:      sessionstore.EventMessageTokens,
			SessionID: r.SessionID,
			AppID:     snap.AppID,
			UserID:    snap.UserID,
			MsgTokens: &sessionstore.MessageTokensPayload{
				Seq: c.Seq, Tokens: c.Tokens, Model: r.Model,
			},
		})
	}

	resBrain := d.sessionWindowBrain(snap)
	gw := d.gatewayModelWindow(resBrain.Model)
	res := contextsvc.ResolveWithRuntimeAndGateway(snap, resBrain, 0, gw)
	if !res.WindowKnown && resBrain.Model != "" {
		d.warmModelWindowOnce(snap.UserID, resBrain.Model)
	}
	resThr := d.sessionCompactionThreshold(snap)
	pressure := res.Pressure
	available := res.Remaining
	if res.MaxTokens > 0 {
		pressure = float64(total) / float64(res.MaxTokens)
		available = res.MaxTokens - total
		if available < 0 {
			available = 0
		}
	}
	persisted := persistedBreakdown(breakdown)
	same := snap.ContextMeasured == measured &&
		snap.ContextTokens == total &&
		snap.ContextSystemTokens == system &&
		snap.ContextToolsTokens == tools &&
		snap.ContextMessageTokens == messages &&
		sameContextBreakdown(snap.ContextBreakdown, persisted)
	if same && d.contextTracker != nil {
		if prev, hasPrev := d.contextTracker.Get(r.SessionID); hasPrev {
			same = prev.Window == res.Window && prev.Limit == res.MaxTokens && prev.WindowKnown == res.WindowKnown
		}
	}
	if !same {
		_, _ = d.sessionStore.Append(context.Background(), sessionstore.Event{
			Type:      sessionstore.EventContextTokens,
			SessionID: r.SessionID,
			AppID:     snap.AppID,
			UserID:    snap.UserID,
			CtxTokens: &sessionstore.ContextTokensPayload{
				Measured:    measured,
				Total:       total,
				System:      system,
				Tools:       tools,
				Messages:    messages,
				Window:      res.Window,
				Limit:       res.MaxTokens,
				WindowKnown: res.WindowKnown,
				Source:      sessionstore.TokenSourceExact,
				Threshold:   resThr,
				CompactAt:   contextsvc.CompactionTriggerPoint(res.MaxTokens, resThr),
				Pressure:    pressure,
				Available:   available,
				Generation:  r.Generation,
				Breakdown:   persisted,
			},
		})
		snap = st.Snapshot()
	}
	if d.contextTracker != nil {
		view := contextsvc.ViewFromSnapshotWithRuntimeAndGateway(snap, resBrain, 0, gw).
			WithExactTotal(total, system, tools, messages).
			WithBreakdown(breakdown)
		d.contextTracker.Put(r.SessionID, view)
	}
	d.maybeTriggerCompaction(r.SessionID, snap.CompactionInflight, total, res.WindowKnown, res.MaxTokens, resThr)
}

// compactionCooldown rate-limits proactive compaction per session. Without it,
// a context that stays above the trigger AND can't be reduced (a single giant
// turn where SafeSplitIndexBudget finds cut=0 — no safe split point) loops
// forever: CompactSession → recount → onContextRecomputed → maybeTrigger →
// CompactSession … dozens of times a second, each a no-op (dropped=0). The
// cooldown guarantees at most one proactive attempt per session per window, so
// a non-reducible context settles instead of spinning.
const compactionCooldown = 20 * time.Second

func (d *Daemon) maybeTriggerCompaction(sessionID string, inflight bool, total int, windowKnown bool, maxTokens int, threshold float64) {
	if d.compactor == nil || sessionID == "" || inflight || !windowKnown || maxTokens <= 0 || threshold <= 0 {
		return
	}
	// Never compact PROACTIVELY while a turn is running. During a turn the
	// synchronous guardContextPressure (engine.go, between LLM calls) owns
	// compaction — it compacts and then continues on the reduced context. A
	// background compaction firing in parallel would mutate the session history
	// out from under the in-flight turn (the agent would be answering on a
	// context being cut beneath it). Proactive compaction is only for a session
	// AT REST, between turns.
	if d.sessionRunner != nil && d.sessionRunner.IsRunning(sessionID) {
		return
	}
	trigger := contextsvc.CompactionTriggerPoint(maxTokens, threshold)
	if total < trigger {
		return
	}
	// Cooldown: skip if we attempted a proactive compaction for this session
	// within the last window. Breaks the no-op re-compaction loop.
	now := time.Now()
	if last, ok := d.compactionAttempt.Load(sessionID); ok {
		if now.Sub(last.(time.Time)) < compactionCooldown {
			return
		}
	}
	d.compactionAttempt.Store(sessionID, now)

	jwt := ""
	if d.sessionRunner != nil {
		jwt = d.sessionRunner.LastJWT(sessionID)
	}
	ctx := contextcompact.WithCause(llm.WithUserJWT(context.Background(), jwt),
		contextcompact.Cause{Reason: contextcompact.CauseThresholdAtRest, Measured: total, Trigger: trigger, Limit: maxTokens})
	safego.Go("daemon.proactiveCompaction", func() {
		if err := d.compactor.CompactSession(ctx, sessionID, "", 0); err != nil {
			d.logger.Warn("context: proactive compaction failed",
				slog.String("session_id", sessionID), slog.String("err", err.Error()))
		}
	})
}

func (d *Daemon) brainFor(appID string) schema.Brain {
	b, _ := d.brainAndBYOK(appID)
	return b
}

func (d *Daemon) brainAndBYOK(appID string) (schema.Brain, bool) {
	if d.appMgr == nil || appID == "" {
		return schema.Brain{}, false
	}
	app, err := d.appMgr.Get(context.Background(), appID)
	if err != nil || app == nil || app.Definition == nil || len(app.Definition.Agents) == 0 {
		return schema.Brain{}, false
	}
	return app.Definition.Agents[0].Brain, app.Meta != nil && app.Meta.BYOK
}

// sessionCompactionThreshold reads the app's declared trigger, or the runtime
// default. The client must never guess it.
func (d *Daemon) sessionCompactionThreshold(snap sessionstore.SessionSnapshot) float64 {
	if d.appMgr == nil || snap.AppID == "" {
		return contextsvc.DefaultCompactionThreshold
	}
	app, err := d.appMgr.Get(context.Background(), snap.AppID)
	if err != nil || app == nil || app.Definition == nil {
		return contextsvc.DefaultCompactionThreshold
	}
	var appCtx, mainCtx, agentCtx *schema.ContextConfig
	if rt := app.Definition.Runtime; rt != nil {
		appCtx = rt.Context
	}
	if _, mb := resolveEntryAgent(app.Definition, ""); mb != nil {
		mainCtx = mb.Context
	}
	if _, brain := resolveEntryAgent(app.Definition, snap.EntryAgent); brain != nil {
		agentCtx = brain.Context
	}
	on := true
	thr := 0.0
	for _, cc := range []*schema.ContextConfig{appCtx, mainCtx, agentCtx} {
		if cc == nil {
			continue
		}
		if cc.AutoCompact != nil {
			on = *cc.AutoCompact
		}
		if cc.CompressionTrigger > 0 {
			thr = cc.CompressionTrigger
		}
	}
	if !on {
		return 0
	}
	if thr == 0 {
		thr = contextsvc.DefaultCompactionThreshold
	}
	return thr
}

func (d *Daemon) sessionWindowBrain(snap sessionstore.SessionSnapshot) schema.Brain {
	base := d.brainFor(snap.AppID)
	if d.appMgr == nil || snap.AppID == "" {
		return base
	}
	app, err := d.appMgr.Get(context.Background(), snap.AppID)
	if err != nil || app == nil || app.Definition == nil {
		return base
	}
	entryID, brain := resolveEntryAgent(app.Definition, snap.EntryAgent)
	if brain == nil {
		return base
	}
	eff := *brain
	if ov := snap.ModelOverrides[entryID]; ov != "" {
		eff.Model = ov
	}
	gw := d.gatewayModelWindow(eff.Model)
	brainMax := 0
	reserved := 0
	if eff.Context != nil {
		brainMax = eff.Context.MaxTokens
		reserved = eff.Context.OutputReserved
	}
	runtimeMax := 0
	if app.Definition.Runtime != nil && app.Definition.Runtime.Context != nil {
		runtimeMax = app.Definition.Runtime.Context.MaxTokens
	}
	// When the session selected a different model, the yaml MaxTokens belongs
	// to the previous model — ignore it until gateway/session supply a window.
	if ov := snap.ModelOverrides[entryID]; ov != "" && ov != brain.Model {
		brainMax = 0
	}
	w := contextsvc.PickWindow(eff.Model, snap.EntryModelWindow, gw, brainMax, runtimeMax)
	if w > 0 {
		eff.Context = &schema.ContextConfig{MaxTokens: w, OutputReserved: reserved}
	} else if ov := snap.ModelOverrides[entryID]; ov != "" && ov != brain.Model {
		// Unknown override window: clear stale yaml max so Resolve does not
		// keep the previous model's budget.
		if eff.Context != nil {
			cc := *eff.Context
			cc.MaxTokens = 0
			eff.Context = &cc
		}
	}
	return eff
}

type ctxParts struct {
	system []unique.Handle[string]
	tools  []llm.ToolSpec
}

func toolTexts(tools []llm.ToolSpec) []string {
	out := make([]string, 0, len(tools))
	for i := range tools {
		if b, err := json.Marshal(tools[i]); err == nil {
			out = append(out, string(b))
		}
	}
	return out
}

// shareTexts makes the sessions of an app hold one copy of its prompt and tools.
func shareTexts(texts []string) []unique.Handle[string] {
	out := make([]unique.Handle[string], len(texts))
	for i, t := range texts {
		out[i] = unique.Make(t)
	}
	return out
}

func sharedTexts(handles []unique.Handle[string]) []string {
	out := make([]string, len(handles))
	for i, h := range handles {
		out[i] = h.Value()
	}
	return out
}

func (d *Daemon) recordContextParts(sessionID string, system []string, tools []llm.ToolSpec) {
	if sessionID == "" {
		return
	}
	d.ctxParts.Store(sessionID, ctxParts{system: shareTexts(system), tools: tools})
	d.touchContext(sessionID)
}

const ollamaDefaultBaseURL = "http://localhost:11434"

type hybridCounter struct {
	anthropic        *tokencount.AnthropicCounter
	gemini           *tokencount.GeminiCounter
	gateway          *tokencount.GatewayCounter
	ollama           *tokencount.OllamaResolver
	gatewayURL       string
	gatewayRealModel func(ctx context.Context, jwt, alias string) (string, bool)
	logger           *slog.Logger
	unsupported      sync.Map
}

const gatewayCountRetryAfter = time.Hour

func (h *hybridCounter) gatewayCannotCount(provider, model string) bool {
	v, ok := h.unsupported.Load(provider + "|" + model)
	return ok && time.Since(v.(time.Time)) < gatewayCountRetryAfter
}

func (h *hybridCounter) CountTotal(ctx context.Context, texts []string, provider, model string, auth contextsvc.Auth) (int, error) {
	counts, err := h.CountEach(ctx, texts, provider, model, auth)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	return total, nil
}

func (h *hybridCounter) log() *slog.Logger {
	if h.logger != nil {
		return h.logger
	}
	return slog.Default()
}

func (h *hybridCounter) CountEach(ctx context.Context, texts []string, provider, model string, auth contextsvc.Auth) ([]int, error) {
	// The process counts every model with a public tokenizer. Only the others ask their provider, below.
	if counts, ok := countEachHere(texts, model); ok {
		return counts, nil
	}
	// The gateway names the model behind an alias the engine does not know.
	alias := model
	model = h.realModel(ctx, model, auth)
	if model != alias {
		if counts, ok := countEachHere(texts, model); ok {
			return counts, nil
		}
	}

	if auth.APIKey != "" {
		switch strings.ToLower(provider) {
		case "anthropic":
			counts, err := h.anthropic.CountEach(ctx, texts, alias, auth.APIKey, auth.BaseURL)
			if err == nil {
				h.log().Info("tokencount: counted via anthropic direct", slog.String("model", model))
				return counts, nil
			}
			h.log().Warn("tokencount: anthropic direct failed", slog.String("model", model), slog.String("err", err.Error()))
		case "google":
			counts, err := h.gemini.CountEach(ctx, texts, alias, auth.APIKey, auth.BaseURL)
			if err == nil {
				h.log().Info("tokencount: counted via gemini direct", slog.String("model", model))
				return counts, nil
			}
			h.log().Warn("tokencount: gemini direct failed", slog.String("model", model), slog.String("err", err.Error()))
		}
	}
	if auth.UserJWT != "" && h.gatewayURL != "" {
		if !h.gatewayCannotCount(provider, alias) {
			counts, err := h.gateway.CountEach(ctx, texts, provider, alias, h.gatewayURL, auth.UserJWT)
			if err == nil {
				h.log().Info("tokencount: counted via gateway", slog.String("provider", provider), slog.String("model", model))
				return counts, nil
			}
			if strings.Contains(err.Error(), "HTTP 501") {
				h.unsupported.Store(provider+"|"+alias, time.Now())
			} else {
				h.log().Warn("tokencount: gateway count_tokens failed", slog.String("provider", provider), slog.String("model", model), slog.String("err", err.Error()))
			}
		}
	}
	if strings.EqualFold(provider, "ollama") && h.ollama != nil {
		baseURL := auth.BaseURL
		if baseURL == "" {
			baseURL = ollamaDefaultBaseURL
		}
		if repo, ok := h.ollama.ResolveHFRepo(ctx, baseURL, model); ok && repo != model {
			if counts, ok := countEachHere(texts, repo); ok {
				return counts, nil
			}
		}
	}
	return nil, fmt.Errorf("tokencount: nobody can count tokens for model %q", alias)
}

func countEachHere(texts []string, model string) ([]int, bool) {
	out := make([]int, len(texts))
	for i, t := range texts {
		n, ok := tokencount.OfflineExactCount(t, model)
		if !ok {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

// realModel is the tokenizer repository the gateway names for an alias, or the alias itself.
func (h *hybridCounter) realModel(ctx context.Context, alias string, auth contextsvc.Auth) string {
	if auth.UserJWT == "" || h.gatewayRealModel == nil {
		return alias
	}
	if real, ok := h.gatewayRealModel(ctx, auth.UserJWT, alias); ok && strings.Contains(real, "/") {
		return real
	}
	return alias
}

type contextViewSource struct{ d *Daemon }

func (v *contextViewSource) ContextView(sessionID string) (contextsvc.View, bool) {
	st, err := v.d.sessionStore.State(sessionID)
	if err != nil || st == nil {
		return contextsvc.View{}, false
	}
	snap := st.Snapshot()
	msgs := snap.Messages
	if snap.ContextCompaction != nil && snap.ContextCompaction.CutoffSeq > 0 {
		recap, _ := contextcompact.EffectiveSummary(snap)
		msgs = contextcompact.ApplyViewPinned(msgs, snap.ContextCompaction.CutoffSeq, recap, snap.ContextCompaction.PinnedSeqs)
	}
	// Mirror exactly what buildLLMMessages sends to the model: old large tool
	// results (beyond the last 4) are elided to a short ref. Counting the full
	// verbatim results here made the gauge read ~48% after compaction while the
	// model was actually receiving far less - so the gauge now reflects the
	// real prompt, and the drop after compaction is visible. Keep in sync with
	// microCompactKeepRecent / microCompactMinBytes in engine.go.
	msgs = contextcompact.MicroCompact(msgs, v.d.obsParams(snap.AppID, snap.EntryAgent))
	messages := make([]contextsvc.Msg, 0, len(msgs))
	for i := range msgs {
		messages = append(messages, contextsvc.Msg{
			Seq:    msgs[i].Seq,
			Role:   msgs[i].Role,
			Text:   plainText(msgs[i]),
			Tokens: msgs[i].Tokens,
			Model:  msgs[i].TokensModel,
		})
	}
	p, partsSet := v.d.ctxParts.Load(sessionID)
	if !partsSet {
		return contextsvc.View{}, false
	}
	parts := p.(ctxParts)
	view := contextsvc.View{
		Messages: messages,
		System:   sharedTexts(parts.system),
		Tools:    toolTexts(parts.tools),
	}
	if len(view.System) == 0 && len(view.Tools) == 0 && len(view.Messages) == 0 {
		return contextsvc.View{}, false
	}
	var byok bool
	view.Provider, view.Model, byok = v.brain(snap.AppID, snap.EntryAgent)
	sb := v.d.sessionWindowBrain(snap)
	if sb.Provider != "" {
		view.Provider = sb.Provider
	}
	if sb.Model != "" {
		view.Model = sb.Model
	}
	// Credentials are read from the database, and only a model its provider must count needs them.
	if _, here := tokencount.OfflineExactCount("", view.Model); here {
		return view, true
	}
	if byok && v.d.credResolver != nil && snap.UserID != "" {
		if apiKey, baseURL, ok := v.d.credResolver.Lookup(context.Background(), snap.UserID, view.Provider); ok {
			view.Auth.APIKey, view.Auth.BaseURL = apiKey, baseURL
		}
	}
	if view.Auth.APIKey == "" {
		view.Auth.UserJWT = v.d.sessionRunner.LastJWT(sessionID)
	}
	return view, true
}

// obsParams resolves the observation-masking parameters for an app's entry
// agent from its YAML context config (daemon defaults for zeros). Used by the
// background recompute so its masked view matches what buildLLMMessages sends.
func (d *Daemon) obsParams(appID, entryAgent string) contextcompact.ObsParams {
	if d.appMgr != nil && appID != "" {
		if app, err := d.appMgr.Get(context.Background(), appID); err == nil && app != nil && app.Definition != nil {
			if _, b := resolveEntryAgent(app.Definition, entryAgent); b != nil {
				return contextcompact.ObsParamsOf(b.Context)
			}
		}
	}
	return contextcompact.ObsParamsOf(nil)
}

func (v *contextViewSource) brain(appID, entryAgent string) (provider, model string, byok bool) {
	if v.d.appMgr == nil || appID == "" {
		return "", "", false
	}
	app, err := v.d.appMgr.Get(context.Background(), appID)
	if err != nil || app == nil || app.Definition == nil {
		return "", "", false
	}
	byok = app.Meta != nil && app.Meta.BYOK
	if _, b := resolveEntryAgent(app.Definition, entryAgent); b != nil {
		return b.Provider, b.Model, byok
	}
	return "", "", byok
}

func (d *Daemon) startLocalLLM(ctx context.Context) error {
	cfg := d.cfg.Workers.LLM
	svc, err := llmbifrost.NewService(ctx, llmbifrost.Config{
		GatewayURL:             cfg.GatewayURL,
		AppNamespace:           cfg.AppNamespace,
		Experiment:             cfg.Experiment,
		ExperimentVariant:      cfg.ExperimentVariant,
		ServiceSecret:          firstNonEmptyEnv("TIDE_GATEWAY_SERVICE_SECRET", "TIDE_PHONE_BILLING_SECRET"),
		Concurrency:            cfg.Concurrency,
		BufferSize:             cfg.BufferSize,
		PerProviderConcurrency: cfg.PerProviderConcurrency,
		PerProviderBufferSize:  cfg.PerProviderBufferSize,
		CacheLastMessage:       cacheLastMessage(),
		Logger:                 d.logger,
	})
	if err != nil {
		return fmt.Errorf("models: %w", err)
	}
	client, err := llm.NewClient(llm.ClientConfig{
		Local:   svc,
		Retries: cfg.ClientRetries,
		Timeout: cfg.ClientTimeout,
		Logger:  d.logger,
	})
	if err != nil {
		svc.Shutdown()
		return fmt.Errorf("client: %w", err)
	}
	client.AppOriginOf = d.appOrigin
	d.llmClient = client
	d.llmService = svc
	return nil
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func (d *Daemon) startLLMWorker(ctx context.Context) error {
	cfg := d.cfg.Workers.LLM
	if !cfg.Separate {
		return d.startLocalLLM(ctx)
	}
	binary, err := resolveWorkerBinary(cfg.BinaryPath, "tide-worker-llm")
	if err != nil {
		return fmt.Errorf("locate binary: %w", err)
	}

	env := map[string]string{}
	if cfg.GatewayURL != "" {
		env["TIDE_LLM_GATEWAY_URL"] = cfg.GatewayURL
	}
	if cfg.AppNamespace != "" {
		env["TIDE_LLM_APP_NAMESPACE"] = cfg.AppNamespace
	}
	if cfg.Experiment != "" {
		env["TIDE_LLM_EXPERIMENT"] = cfg.Experiment
	}
	if cfg.ExperimentVariant != "" {
		env["TIDE_LLM_EXPERIMENT_VARIANT"] = cfg.ExperimentVariant
	}
	if cfg.Concurrency > 0 {
		env["TIDE_LLM_CONCURRENCY"] = fmt.Sprintf("%d", cfg.Concurrency)
	}
	if cfg.BufferSize > 0 {
		env["TIDE_LLM_BUFFER"] = fmt.Sprintf("%d", cfg.BufferSize)
	}
	if len(cfg.PerProviderConcurrency) > 0 {
		if b, err := json.Marshal(cfg.PerProviderConcurrency); err == nil {
			env["TIDE_LLM_PER_PROVIDER_CONCURRENCY"] = string(b)
		}
	}
	if len(cfg.PerProviderBufferSize) > 0 {
		if b, err := json.Marshal(cfg.PerProviderBufferSize); err == nil {
			env["TIDE_LLM_PER_PROVIDER_BUFFER"] = string(b)
		}
	}

	client, err := llm.NewClient(llm.ClientConfig{
		Manager: d.workerMgr,
		Kind:    "llm",
		Retries: cfg.ClientRetries,
		Timeout: cfg.ClientTimeout,
		Logger:  d.logger,
	})
	if err != nil {
		return fmt.Errorf("client: %w", err)
	}
	client.AppOriginOf = d.appOrigin
	d.llmClient = client

	d.spawnPoolAsync(ctx, worker.Spec{
		Kind:         "llm",
		Binary:       binary,
		Count:        cfg.Count,
		Env:          env,
		StartTimeout: cfg.StartTimeout,
		StopTimeout:  cfg.StopTimeout,
		BackoffMin:   cfg.BackoffMin,
		BackoffMax:   cfg.BackoffMax,
		MaxFailures:  cfg.MaxFailures,
		HealthEvery:  cfg.HealthEvery,
	}, func() {
		d.logger.Info("daemon: LLM worker pool ready",
			slog.Int("count", cfg.Count),
			slog.String("binary", binary),
			slog.String("gateway_url", cfg.GatewayURL))
	})
	return nil
}

func (d *Daemon) startWorkerPools(ctx context.Context) []string {
	pools := d.cfg.Workers.Pools
	if len(pools) == 0 {
		return nil
	}
	var workerised []string
	for _, p := range pools {
		workerised = append(workerised, p.Modules...)
		pool := p
		go func() {
			defer safego.Recover("server.startWorkerPools")
			if err := d.startOneWorkerPool(ctx, pool); err != nil {
				d.logger.Error("daemon: worker pool failed in background; its modules stay unavailable until it recovers",
					slog.String("pool_id", pool.ID),
					slog.Any("modules", pool.Modules),
					slog.String("err", err.Error()),
				)
			}
		}()
	}
	return workerised
}

func (d *Daemon) startOneWorkerPool(ctx context.Context, p config.WorkerPool) error {
	if p.ID == "" {
		return errors.New("worker pool : empty id")
	}
	if len(p.Modules) == 0 {
		return fmt.Errorf("worker pool %q : no modules declared", p.ID)
	}

	binary, err := resolveWorkerBinary(p.BinaryPath, "tide-worker")
	if err != nil {
		return fmt.Errorf("worker pool %q : locate binary: %w", p.ID, err)
	}

	env := make(map[string]string, len(p.Env)+2)
	env["TIDE_WORKER_MODULES"] = strings.Join(p.Modules, ",")
	if p.Transport == "unix" {
		sockDir := filepath.Join(os.TempDir(), "tide-sockets", p.ID) + string(os.PathSeparator)
		env[worker.EnvBindKey] = "unix:" + sockDir
	}
	for k, v := range p.Env {
		env[k] = v
	}
	if d.gatewayAddr != "" {
		env[gateway.EnvGatewayAddr] = d.gatewayAddr
		env[gateway.EnvGatewaySecret] = d.gatewaySecret
		if d.embeddingsClient != nil {
			env[gateway.EnvGatewayEmbeds] = "1"
		}
	}

	count := p.Count
	if count <= 0 {
		count = 1
	}
	startTO := p.StartTimeout
	if startTO <= 0 {
		startTO = 15 * time.Second
	}

	if err := d.workerMgr.Spawn(ctx, worker.Spec{
		Kind:         worker.Kind(p.ID),
		Binary:       binary,
		Count:        count,
		Env:          env,
		StartTimeout: startTO,
		StopTimeout:  p.StopTimeout,
		BackoffMin:   p.BackoffMin,
		BackoffMax:   p.BackoffMax,
		MaxFailures:  p.MaxFailures,
	}); err != nil {
		return fmt.Errorf("worker pool %q : spawn: %w", p.ID, err)
	}

	invokeTO := p.InvokeTimeout
	for _, modID := range p.Modules {
		opts := proxy.Options{
			ModuleID:      modID,
			Kind:          worker.Kind(p.ID),
			Picker:        d.workerMgr,
			InvokeTimeout: invokeTO,
			Logger:        d.logger,
		}
		if modID == "mcp" && d.mcpOAuth != nil {
			opts.AuthResolver = d.mcpOAuth
		}
		px, err := proxy.New(ctx, opts)
		if err != nil {
			d.logger.Error("daemon: proxy create failed",
				slog.String("pool_id", p.ID),
				slog.String("module_id", modID),
				slog.String("err", err.Error()),
			)
			continue
		}
		if err := d.bus.Register(px); err != nil {
			d.logger.Error("daemon: bus register proxy failed",
				slog.String("module_id", modID),
				slog.String("err", err.Error()),
			)
			continue
		}
		d.logger.Info("daemon: worker-hosted module ready",
			slog.String("pool_id", p.ID),
			slog.String("module_id", modID),
			slog.Int("workers", count),
		)
	}
	return nil
}

func resolveWorkerBinary(explicit, defaultName string) (string, error) {
	if explicit != "" {
		abs, _ := filepath.Abs(explicit)
		if _, err := os.Stat(abs); err == nil {
			return abs, nil
		}
		return "", fmt.Errorf("configured binary %s not found", explicit)
	}
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(exe)
		name := defaultName
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	if p, err := exec.LookPath(defaultName); err == nil {
		return p, nil
	}
	return "", errors.New("worker binary not found in config, alongside daemon, or in PATH")
}

// forgetSessionCaches frees what the daemon keeps for a session the store
// dropped from memory. Work still running for it keeps its part.
func (d *Daemon) forgetSessionCaches(sid string) {
	d.ctxParts.Delete(sid)
	d.compactionAttempt.Delete(sid)
	d.identityVars.Delete(sid)
	guardCache.Delete(sid)
	d.sessionRunner.Forget(sid)
	d.summaryMaintainer.Forget(sid)
	d.summarySlider.Forget(sid)
	d.treeBuilder.Forget(sid)
}

func cacheLastMessage() bool {
	if v := strings.TrimSpace(os.Getenv("TIDE_LLM_CACHE_LAST_MESSAGE")); v != "" {
		return envOn("TIDE_LLM_CACHE_LAST_MESSAGE")
	}
	return envOn("TIDE_CONTEXT_RECALL")
}

func breakdownOf(p harness.ContextParts) *contextsvc.Breakdown {
	b := &contextsvc.Breakdown{ContextBreakdown: sessionstore.ContextBreakdown{
		Total: p.Total, Instructions: p.Instructions, Tools: p.Tools, Summary: p.Summary, Recalls: p.Recalls,
		User: p.User, LastUser: p.LastUser, Assistant: p.Assistant, ToolCalls: p.ToolCalls, ToolResults: p.ToolResults,
		Media: p.Media, Framing: p.Framing, FramingMeasured: p.FramingMeasured, Exact: p.Exact,
	}}
	for _, t := range p.ToolList {
		b.ToolList = append(b.ToolList, contextsvc.ToolTokens{Name: t.Name, Tokens: t.Tokens})
	}
	sort.SliceStable(b.ToolList, func(i, j int) bool { return b.ToolList[i].Tokens > b.ToolList[j].Tokens })
	return b
}

// persistedBreakdown is the part of a breakdown the session's journal keeps: the tool list is read from the view.
func persistedBreakdown(b *contextsvc.Breakdown) *sessionstore.ContextBreakdown {
	if b == nil {
		return nil
	}
	out := b.ContextBreakdown
	return &out
}
