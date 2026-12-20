package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/credentials"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type chatLLM interface {
	Chat(ctx context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error)
}

type contextCompactor struct {
	store        *sessionstore.Bus
	apps         appmgr.Manager
	llm          chatLLM
	logger       *slog.Logger
	credResolver *credentials.Resolver
	appSecrets   appSecretGetter
	touch        func(sessionID string)
	touchSync    func(sessionID string)
	modelWindow  func(model string) int
	recount      func(sessionID string)

	nonBlocking bool
	// summaryFailed is when the model last failed to summarize each session.
	summaryFailed   sync.Map
	hotPathTruncate bool
	slide           bool
	slideKeep       float64
	pin             bool
	userReserve     int
	prepare         func(sessionID, jwt string)

	// customerOf names the owner of a conversation held with one of their customers ("" for any other session): its
	// summary keeps what the agent needs, and afterCompact, when set, adds the customer's record.
	customerOf   func(ctx context.Context, sessionID string) string
	afterCompact func(sessionID string)

	// inFlight serializes compaction per session. Any caller (the turn's
	// synchronous guard, the proactive background path, emergency) that tries to
	// compact a session already being compacted skips immediately, so the
	// "3 compactions in parallel" concurrency can't happen — one at a time. A request that does not fit waits for the
	// running one instead: without it, messages would leave the request with no summary.
	inFlight  sync.Map // sessionID -> chan struct{}, closed when the compaction ends
	tree      *treeBuilder
	recalled  bool
	treeShare float64
}

func newContextCompactor(store *sessionstore.Bus, apps appmgr.Manager, client chatLLM, logger *slog.Logger) *contextCompactor {
	return &contextCompactor{store: store, apps: apps, llm: client, logger: logger}
}

// lastUserMessageIndex returns the index of the most recent user message, or -1
// if there is none. That message is the current turn's instruction; compaction
// never cuts past it.
func truncateKeepingInstruction(snap sessionstore.SessionSnapshot, keepRecent, budget int, pin bool, model string) contextcompact.Result {
	res := contextcompact.TruncateBudget(snap.Messages, keepRecent, budget, snap.Goal, model)
	if pin {
		return res
	}
	if lastUser := lastUserMessageIndex(snap.Messages); lastUser >= 0 && res.CutoffSeq >= snap.Messages[lastUser].Seq {
		res = contextcompact.TruncateBudget(snap.Messages, keepRecent, 0, snap.Goal, model)
	}
	return res
}

func lastUserMessageIndex(msgs []sessionstore.Message) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return i
		}
	}
	return -1
}

func (c *contextCompactor) CompactSession(ctx context.Context, sessionID, strategy string, keepLast int) error {
	if c == nil || c.store == nil || sessionID == "" {
		return nil
	}
	// Serialize per session: if a compaction is already running for this session,
	// skip this one instead of running a concurrent one. LoadOrStore is atomic,
	// so exactly one caller wins the lock.
	done := make(chan struct{})
	for {
		running, busy := c.inFlight.LoadOrStore(sessionID, done)
		if !busy {
			break
		}
		if !contextcompact.CauseOf(ctx).OverLimit() {
			return nil
		}
		before := c.cutoffOf(sessionID)
		select {
		case <-running.(chan struct{}):
		case <-ctx.Done():
			return ctx.Err()
		}
		if c.cutoffOf(sessionID) > before {
			return nil
		}
	}
	defer func() {
		c.inFlight.Delete(sessionID)
		close(done)
	}()
	state, err := c.store.State(sessionID)
	if err != nil || state == nil {
		return err
	}
	snap := state.Snapshot()

	if c.recount != nil {
		c.recount(sessionID)
		if st, serr := c.store.State(sessionID); serr == nil && st != nil {
			snap = st.Snapshot()
		}
	}

	cfg, brain, agentID, byok := c.resolveContextConfig(ctx, snap.AppID, sessionID)

	snap.Messages = contextcompact.Sized(snap.Messages, snap.Recalls, contextcompact.ObsParamsOf(cfg), brain.Model)

	keepRecent := keepLast
	if keepRecent <= 0 && cfg != nil {
		keepRecent = cfg.KeepRecent
	}
	keepRecent = contextcompact.KeepRecentOrDefault(keepRecent)

	if strategy == "" && cfg != nil {
		strategy = string(cfg.Strategy)
	}
	if strategy == "" {
		strategy = contextcompact.StrategySummarize
	}
	summaryMax := summaryMaxTokens(cfg)

	// The budget (target 30% of the window) is the primary driver: it's what
	// forces a real reduction. keepRecent is a comfort floor inside
	// SafeSplitIndexBudget.
	msgBudget := contextMessageBudget(cfg, brain, snap, c.modelWindow)
	treeRecap := 0
	if c.tree != nil && strategy == contextcompact.StrategySummarize {
		total := contextBudgetAt(cfg, brain, snap, c.modelWindow, 0, 0)
		treeRecap = int(float64(total) * c.treeShare)
		msgBudget = max(total-treeRecap, minMessageBudget)
	}
	cut := contextcompact.SafeSplitIndexBudget(snap.Messages, keepRecent, msgBudget, brain.Model)

	// Never cut past the last user message: that message is the instruction the
	// current turn is executing, so it must stay in the view. Capping the cut
	// there keeps it (and the whole in-flight turn) intact — the running turn
	// simply resumes on the reduced context, with NO replayed message persisted
	// (which is what used to spawn an empty bubble on the client). Older turns
	// before it are still summarised, and observation masking has already shrunk
	// this turn's big tool results, so a long turn is reduced without dropping
	// the instruction. If the turn IS the whole history (nothing before the user
	// message), cut lands at 0 and the proactive cooldown stops any retry loop.
	if lastUser := lastUserMessageIndex(snap.Messages); lastUser >= 0 && !c.pin {
		if cut > lastUser {
			cut = lastUser
		}
		if tail := len(snap.Messages) - lastUser; keepRecent < tail {
			keepRecent = tail
		}
	}
	cause := c.causeOf(ctx, snap, cfg, brain)
	if cut == 0 {
		// Nothing safe to drop (e.g. a single giant turn with no orphan-free
		// split point). Not an error, but log it once so a context stuck above
		// the trigger is visible rather than silently spinning — the proactive
		// path's cooldown is what actually stops the retry loop.
		if c.logger != nil {
			c.logger.Info("compactor: no compactable split (cut=0), leaving context as-is",
				slog.String("session_id", sessionID), slog.String("reason", cause.Reason),
				slog.Int("measured", cause.Measured), slog.Int("trigger", cause.Trigger), slog.Int("limit", cause.Limit),
				slog.Int("messages", len(snap.Messages)), slog.Int("msg_budget", msgBudget))
		}
		return nil
	}
	effectiveStrategy := contextcompact.StrategyTruncate
	if strategy == contextcompact.StrategySummarize {
		effectiveStrategy = contextcompact.StrategySummarize
	}
	need := leastGain(cause)
	tokensBefore := viewTokens(snap, brain.Model)
	sliding := c.nonBlocking && c.slide && contextcompact.IsHotPath(ctx)
	var ready *contextcompact.Result
	readyMethod := ""
	if strategy == contextcompact.StrategySummarize && !sliding {
		ready, readyMethod = c.readyCut(snap, cut, treeRecap, need, brain.Model)
	}
	if ready != nil && tokensBefore-c.tokensAfter(snap, *ready, brain.Model) < need {
		ready = nil
		// What is ready frees too little. While the next request still fits, a turn does not wait for a better summary:
		// the background makes one, and the compaction that uses it frees what it must.
		if contextcompact.IsHotPath(ctx) && cause.Limit > 0 && cause.Measured < cause.Limit {
			c.notWorthIt(sessionID, cause, need, "the prepared summary covers too little")
			if c.prepare != nil {
				c.prepare(sessionID, llm.UserJWTFromContext(ctx))
			}
			return nil
		}
	}
	if failed, ok := c.summaryFailed.Load(sessionID); ok && ready == nil && automatic(cause) && cause.Measured < cause.Limit && time.Since(failed.(time.Time)) < summaryRetryAfter {
		c.notWorthIt(sessionID, cause, need, "the model failed to summarize a moment ago and the request still fits")
		return nil
	}
	if ready == nil && messageTokens(snap.Messages[:cut], brain.Model) < need {
		c.notWorthIt(sessionID, cause, need, "the messages that can leave the context hold too little")
		return nil
	}

	if _, err = c.store.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventContextCompacting,
		SessionID: sessionID,
		AppID:     snap.AppID,
		UserID:    snap.UserID,
		CtxCompact: withCause(cause, sessionstore.ContextCompactPayload{
			CutoffSeq:       snap.Messages[cut-1].Seq,
			KeepRecent:      keepRecent,
			Strategy:        effectiveStrategy,
			MessagesDropped: cut,
			TokensBefore:    tokensBefore,
		}),
	}); err != nil {
		return fmt.Errorf("compactor: persist context_compacting: %w", err)
	}

	var res contextcompact.Result
	method := "truncate"
	recover := false
	var summarizedSeq uint64
	switch strategy {
	case contextcompact.StrategySummarize:
		applied := ready != nil
		if applied {
			res, method = *ready, readyMethod
		}
		if !applied && (sliding || (c.nonBlocking && c.hotPathTruncate && contextcompact.IsHotPath(ctx))) {
			budget := msgBudget
			if sliding {
				budget = contextMessageBudgetAt(cfg, brain, snap, c.modelWindow, c.slideKeep)
			}
			res, applied = truncateKeepingInstruction(snap, keepRecent, budget, c.pin, brain.Model), true
			recover, summarizedSeq = true, c.recapWithoutSummary(ctx, &res, snap, summaryMax, brain.Model)
			if sliding {
				method = "slide"
			}
		}
		if !applied {
			s := &llmSummarizer{client: c.llm, brain: brain, appID: snap.AppID, sessionID: sessionID, agentID: agentID, byok: byok, userJWT: llm.UserJWTFromContext(ctx), logger: c.logger, resolver: c.credResolver, secrets: c.appSecrets, userID: snap.UserID,
				customer: c.customerOf != nil && c.customerOf(ctx, sessionID) != "", window: c.windowOf(brain, cfg, snap)}
			prior := ""
			if snap.ContextCompaction != nil {
				prior = contextcompact.WithoutNotes(snap.ContextCompaction.Summary)
			}
			msgs := snap.Messages
			owed := c.owedMessages(ctx, sessionID, snap)
			if len(owed) > 0 {
				msgs = append(owed, msgs...)
			}
			res = contextcompact.SummarizeAt(ctx, msgs, len(owed)+cut, s, summaryMax, snap.Goal, prior, c.summaryOptions(brain.Model))
			method = "model"
			if res.SummaryFailed && ctx.Err() == nil {
				c.summaryFailed.Store(sessionID, time.Now())
				if automatic(cause) && cause.Measured < cause.Limit {
					if err := c.closeUnapplied(ctx, snap, cause, contextcompact.OutcomeUnapplied, tokensBefore); err != nil {
						return fmt.Errorf("compactor: persist context_compacted: %w", err)
					}
					c.notWorthIt(sessionID, cause, need, "the model gave no summary and the request still fits: no message leaves the context")
					return nil
				}
				summarizedSeq = c.recapWithoutSummary(ctx, &res, snap, summaryMax, brain.Model)
				recover = c.nonBlocking
			}
		}
	default:
		res = truncateKeepingInstruction(snap, keepRecent, msgBudget, c.pin, brain.Model)
	}

	if ctx.Err() != nil && res.Dropped == 0 {
		dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer dcancel()
		_ = c.closeUnapplied(dctx, snap, cause, contextcompact.OutcomeAborted, tokensBefore)
		if c.logger != nil {
			c.logger.Info("context compaction aborted (turn cancelled) — no cutoff applied",
				slog.String("session_id", sessionID))
		}
		return ctx.Err()
	}

	pins := c.pinsOf(snap, res)
	postMessages := c.tokensAfter(snap, res, brain.Model)
	tokensFreed := tokensBefore - postMessages
	if tokensFreed <= 0 {
		if err := c.closeUnapplied(ctx, snap, cause, contextcompact.OutcomeUnapplied, tokensBefore); err != nil {
			return fmt.Errorf("compactor: persist context_compacted: %w", err)
		}
		c.notWorthIt(sessionID, cause, need, "the recap is as large as the messages it replaces")
		return nil
	}
	newContextTokens := snap.ContextSystemTokens + snap.ContextToolsTokens + postMessages
	_, err = c.store.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventContextCompacted,
		SessionID: sessionID,
		AppID:     snap.AppID,
		UserID:    snap.UserID,
		CtxCompact: withCause(cause, sessionstore.ContextCompactPayload{
			CutoffSeq:        res.CutoffSeq,
			Summary:          res.Summary,
			KeepRecent:       keepRecent,
			Strategy:         res.Strategy,
			MessagesDropped:  res.Dropped,
			TokensBefore:     tokensBefore,
			TokensFreed:      tokensFreed,
			NewContextTokens: newContextTokens,
			Source:           sessionstore.TokenSourceExact,
			Recover:          recover,
			SummarizedSeq:    summarizedSeq,
			PinnedSeqs:       pins,
			PinnedSet:        c.pin,
			Method:           method,
			SummaryBytes:     len(res.Summary),
		}),
	})
	if err != nil {
		return fmt.Errorf("compactor: persist context_compacted: %w", err)
	}
	if !res.SummaryFailed {
		c.summaryFailed.Delete(sessionID)
	}
	if c.logger != nil {
		c.logger.Info("context compacted",
			slog.String("session_id", sessionID),
			slog.String("reason", cause.Reason),
			slog.Int("measured", cause.Measured),
			slog.Int("trigger", cause.Trigger),
			slog.Int("limit", cause.Limit),
			slog.Int("provider_counted", cause.Provider),
			slog.Int("freed", tokensFreed),
			slog.Int("tokens_after", newContextTokens),
			slog.String("strategy", res.Strategy),
			slog.Int("dropped", res.Dropped),
			slog.Uint64("cutoff_seq", res.CutoffSeq))
	}
	if c.afterCompact != nil && res.Dropped > 0 {
		safego.Go("server.afterCompact", func() { c.afterCompact(sessionID) })
	}
	for _, fact := range contextcompact.ExtractNewKeyFacts(res.Summary, snap.Facts) {
		if _, ferr := c.store.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventMemoryFactAdded,
			SessionID: sessionID,
			AppID:     snap.AppID,
			UserID:    snap.UserID,
			Memory:    &sessionstore.MemoryPayload{Fact: fact},
		}); ferr != nil && c.logger != nil {
			c.logger.Warn("compactor: key-fact promotion failed (non-fatal)",
				slog.String("session_id", sessionID), slog.String("err", ferr.Error()))
			break
		}
	}
	// Synchronous exact recount on the just-trimmed transcript, before we
	// return. The EventContextCompacted above already trimmed the messages in
	// the projected state, so this recomputes system+tools+kept-messages
	// tokens exactly and emits the EventContextTokens the client gauge reads -
	// so the gauge drops the instant compaction ends instead of waiting on the
	// async queue (which left it frozen), and the next-turn pressure guard
	// sees the reduced total instead of re-compacting as if nothing was freed.
	// The user is already blocked on this compaction, so the extra synchronous
	// count is affordable. Fall back to the async touch only if no sync path
	// is wired.
	if c.touchSync != nil {
		c.touchSync(sessionID)
	} else if c.touch != nil {
		c.touch(sessionID)
	}
	if c.prepare != nil {
		c.prepare(sessionID, llm.UserJWTFromContext(ctx))
	}
	return nil
}

func (c *contextCompactor) tryApplyPrepared(snap sessionstore.SessionSnapshot) (contextcompact.Result, bool) {
	prep := snap.PreparedSummary
	if prep == nil {
		return contextcompact.Result{}, false
	}
	curCutoff := uint64(0)
	if snap.ContextCompaction != nil {
		curCutoff = snap.ContextCompaction.CutoffSeq
	}
	if prep.CoversSeq <= curCutoff {
		return contextcompact.Result{}, false
	}
	view, dropped, ok := contextcompact.ApplyPrepared(snap.Messages, prep.CoversSeq, prep.Summary)
	if !ok {
		return contextcompact.Result{}, false
	}
	return contextcompact.Result{
		Messages:  view,
		Dropped:   dropped,
		CutoffSeq: prep.CoversSeq,
		Summary:   prep.Summary,
		Strategy:  contextcompact.StrategySummarize,
	}, true
}

// windowOf is the model's context window for a summary call, 0 when unknown.
func (c *contextCompactor) windowOf(brain schema.Brain, cfg *schema.ContextConfig, snap sessionstore.SessionSnapshot) int {
	gw, brainMax := 0, 0
	if c.modelWindow != nil {
		gw = c.modelWindow(brain.Model)
	}
	if cfg != nil {
		brainMax = cfg.MaxTokens
	}
	return contextsvc.PickWindow(brain.Model, snap.EntryModelWindow, gw, brainMax, 0)
}

func (c *contextCompactor) summaryOptions(model string) contextcompact.SummaryOptions {
	return contextcompact.SummaryOptions{FactsRecalled: c != nil && c.recalled, Model: model}
}

func contextMessageBudget(cfg *schema.ContextConfig, brain schema.Brain, snap sessionstore.SessionSnapshot, modelWindow func(string) int) int {
	return contextMessageBudgetAt(cfg, brain, snap, modelWindow, 0)
}

func contextMessageBudgetAt(cfg *schema.ContextConfig, brain schema.Brain, snap sessionstore.SessionSnapshot, modelWindow func(string) int, targetOverride float64) int {
	summaryReserve := 2048
	if cfg != nil && cfg.SummaryMaxTokens > 0 {
		summaryReserve = cfg.SummaryMaxTokens
	}
	return contextBudgetAt(cfg, brain, snap, modelWindow, targetOverride, summaryReserve)
}

func contextBudgetAt(cfg *schema.ContextConfig, brain schema.Brain, snap sessionstore.SessionSnapshot, modelWindow func(string) int, targetOverride float64, recapReserve int) int {
	brainMax, reserved := 0, 0
	if cfg != nil {
		brainMax = cfg.MaxTokens
		reserved = cfg.OutputReserved
	}
	gw := 0
	if modelWindow != nil {
		gw = modelWindow(brain.Model)
	}
	window := contextsvc.PickWindow(brain.Model, snap.EntryModelWindow, gw, brainMax, 0)
	if window <= 0 {
		// Window unknown for a known model — do not invent 32k. Use a
		// generous soft budget so truncate-strategy splits keep more
		// history rather than over-aggressively discarding against a
		// false small limit. Ratio-based triggers already skip when
		// WindowKnown is false.
		window = 1_000_000
	}
	if reserved <= 0 {
		reserved = 4096
	}
	limit := window
	if limit > reserved {
		limit -= reserved
	}

	// Aim to shrink the WHOLE context down to `target` (default 30% of the
	// window), not to refill it: budget for kept messages = target minus the
	// fixed system+tools and a reserve for the summary we prepend. This is what
	// leaves real headroom after compaction so the next turn doesn't immediately
	// re-trip the trigger.
	target := defaultCompactionTarget
	if cfg != nil && cfg.CompactionTarget > 0 {
		target = cfg.CompactionTarget
	}
	if targetOverride > 0 {
		target = targetOverride
	}
	fixed := snap.ContextSystemTokens + snap.ContextToolsTokens
	budget := int(float64(limit)*target) - fixed - recapReserve

	// Small-window fallback: when system+tools already eat past the target, the
	// 30% goal is unreachable. Keep a minimal budget so the last exchange
	// survives (continuity) and compaction still trims everything it can —
	// observation masking has already shrunk the kept results.
	if budget < minMessageBudget {
		budget = minMessageBudget
	}
	return budget
}

const (
	// defaultCompactionTarget: shrink the total context to ~30% of the window.
	defaultCompactionTarget = 0.30
	// minMessageBudget: floor so at least the last user turn + reply is kept for
	// continuity, even on a tiny window where the target is unreachable.
	minMessageBudget = 2000
)

func (c *contextCompactor) resolveContextConfig(ctx context.Context, appID, sessionID string) (*schema.ContextConfig, schema.Brain, string, bool) {
	var brain schema.Brain
	if c.apps == nil || appID == "" {
		return nil, brain, "", false
	}
	app, err := c.apps.Get(ctx, appID)
	if err != nil || app == nil || app.Definition == nil {
		return nil, brain, "", false
	}
	byok := app.Meta != nil && app.Meta.BYOK
	var appCfg *schema.ContextConfig
	if app.Definition.Runtime != nil {
		appCfg = app.Definition.Runtime.Context
	}

	entryAgent := ""
	var modelOverrides, providerOverrides map[string]string
	var outputTokenOverrides map[string]int
	entryModelWindow := 0
	if sessionID != "" {
		if state, serr := c.store.State(sessionID); serr == nil && state != nil {
			s := state.Snapshot()
			entryAgent = s.EntryAgent
			modelOverrides = s.ModelOverrides
			providerOverrides = s.ProviderOverrides
			outputTokenOverrides = s.OutputTokenOverrides
			entryModelWindow = s.EntryModelWindow
		}
	}

	agentID, agentBrain := resolveEntryAgent(app.Definition, entryAgent)
	if agentBrain != nil {
		brain = *agentBrain
	}
	_, mainBrain := resolveEntryAgent(app.Definition, "")
	var mainCtx, thisCtx *schema.ContextConfig
	if mainBrain != nil {
		mainCtx = mainBrain.Context
	}
	if agentBrain != nil {
		thisCtx = agentBrain.Context
	}

	eff := mergeContextConfig(mergeContextConfig(appCfg, mainCtx), thisCtx)
	if eff != nil && eff.SummaryBrain != nil {
		brain = *eff.SummaryBrain
	}
	if brain.Model != "" && agentID != "" {
		if ovr, ok := modelOverrides[agentID]; ok && ovr != "" {
			brain.Model = ovr
			if pov := providerOverrides[agentID]; pov != "" {
				brain.Provider = pov
			}
			if out := outputTokenOverrides[agentID]; out > 0 {
				v := out
				brain.MaxTokens = &v
			}
			if eff != nil {
				eff.MaxTokens = 0
			}
			if c.modelWindow != nil {
				if w := c.modelWindow(brain.Model); w > 0 {
					if eff == nil {
						eff = &schema.ContextConfig{}
					}
					eff.MaxTokens = w
				} else if entryModelWindow > 0 {
					if eff == nil {
						eff = &schema.ContextConfig{}
					}
					eff.MaxTokens = entryModelWindow
				}
			} else if entryModelWindow > 0 {
				if eff == nil {
					eff = &schema.ContextConfig{}
				}
				eff.MaxTokens = entryModelWindow
			}
		}
	}
	return eff, brain, agentID, byok
}

func mergeContextConfig(app, agent *schema.ContextConfig) *schema.ContextConfig {
	if app == nil && agent == nil {
		return nil
	}
	out := schema.ContextConfig{}
	if app != nil {
		out = *app
	}
	if agent != nil {
		if agent.MaxTokens != 0 {
			out.MaxTokens = agent.MaxTokens
		}
		if agent.OutputReserved != 0 {
			out.OutputReserved = agent.OutputReserved
		}
		if agent.Strategy != "" {
			out.Strategy = agent.Strategy
		}
		if agent.KeepRecent != 0 {
			out.KeepRecent = agent.KeepRecent
		}
		if agent.CompressionTrigger != 0 {
			out.CompressionTrigger = agent.CompressionTrigger
		}
		if agent.SummaryMaxTokens != 0 {
			out.SummaryMaxTokens = agent.SummaryMaxTokens
		}
		if agent.SummaryBrain != nil {
			out.SummaryBrain = agent.SummaryBrain
		}
		if agent.Memory != "" {
			out.Memory = agent.Memory
		}
	}
	return &out
}

func buildSummarizerPrompt(maxTokens int) string {
	words := maxTokens * 7 / 10
	if words < 80 {
		words = 80
	}
	return fmt.Sprintf(`You are compacting an AI agent's working session. You are seeing ONLY the OLDER portion of the conversation — the agent will receive your summary followed by the RECENT messages verbatim (those recent messages are NOT shown to you here). Your summary must capture everything the agent needs to understand the full context when it reads both your summary AND the recent messages that follow.

This handoff will become the agent's complete memory of the compacted history. Anything you omit is lost forever. Capture EVERYTHING needed to continue seamlessly; when in doubt, KEEP it.

Produce a dense, factual HANDOFF — never a vague paragraph. Use EXACTLY these sections, each a short header followed by tight bullet points. Omit a section only if it is truly empty:

KEY FACTS: every concrete fact, value, or instruction the user stated or asked to be remembered — codewords, credentials, identifiers, names, numbers, dates, URLs, file paths, exact values, requirements, preferences, decisions, agreements, and explicit constraints — recorded VERBATIM. MANDATORY: never drop, paraphrase, or compress these.
LAST USER REQUEST: the exact verbatim text of the LAST thing the user asked or requested in this compacted portion. Copy it word-for-word. MANDATORY even if it seems simple or already captured elsewhere.
MISSION: the user's overall goal and intent in their own words.
TASK & PLAN: what is being worked on right now, the chosen approach/strategy, and key design decisions.
PROGRESS: what has been done, what now works, and key decisions made and WHY.
FILES & ARTIFACTS: files or resources created/modified, their role, and important paths or contents.
OPEN ITEMS: what remains, blockers, unanswered questions, and the immediate next step.
PITFALLS: errors hit and how they were fixed, hard constraints, and things to avoid.

LENGTH BUDGET: aim to keep the handoff under about %d words so it is COMPLETE and never cut off mid-sentence. If everything does not fit, compress WORDING — never drop information: tighten PROGRESS/FILES/PITFALLS phrasing first, but ALWAYS keep KEY FACTS complete and verbatim, plus MISSION, OPEN ITEMS and the immediate next step.

Preserve concrete specifics: names, paths, identifiers, numbers, exact user requirements and wording. Invent nothing that is not in the conversation. If the input begins with a prior recap, MERGE it with the newer messages into one up-to-date handoff — do not just append, and carry EVERY prior KEY FACT and open item forward UNCHANGED (re-summarising must never lose a fact an earlier pass kept). No preamble, no sign-off — output only the sections.`, words)
}

func (s *llmSummarizer) prompt(maxTokens int) string {
	if s.customer {
		return buildCustomerSummarizerPrompt(maxTokens)
	}
	return buildSummarizerPrompt(maxTokens)
}

// buildCustomerSummarizerPrompt is the handoff of an agent's conversation with one customer: who they are, what they
// want, every order, payment and promise word for word, so the agent goes on as if it had never forgotten.
func buildCustomerSummarizerPrompt(maxTokens int) string {
	words := max(maxTokens*7/10, 80)
	return fmt.Sprintf(`You are compacting the older part of a conversation between a business's agent and ONE customer. The agent will read your handoff, then the recent messages verbatim (not shown to you). Anything you omit is lost: the agent must go on with this customer as if it had never forgotten anything. When in doubt, KEEP it.

Write a dense, factual handoff with EXACTLY these sections, short headers and tight bullets; omit a section only when truly empty:

CUSTOMER: name, phone, address or landmark, delivery zone, language and tone they use, sizes, tastes, budget, who the purchases are for, anything they asked the business to remember. VERBATIM.
WHAT THEY WANT NOW: their current need or question, in their own words.
ORDERS & PAYMENTS: every order and payment link with its reference, items with options and quantities, amounts and currency, delivery fee, payment way, and its last known state (to pay, paid, on the way, delivered, cancelled, replaced, link expired). References and amounts copied EXACTLY, never rounded or rewritten.
BOOKINGS: every appointment or table with its id, day, time, service and state.
AGREED & PROMISED: prices or discounts agreed, delays, gifts, what the agent promised to do or check, what the owner said.
KEY FACTS: one bullet per order or payment reference, booking id, amount and phone number above, copied EXACTLY; with a prior recap, every one of its KEY FACTS carried forward unchanged.
OPEN ITEMS: questions not answered yet, what the agent must do next, anything waiting on the owner.
LAST CUSTOMER MESSAGE: the customer's last message in this part, word for word.

LENGTH BUDGET: about %d words. If everything does not fit, shorten the wording, never drop a reference, an amount, a promise or an open item. Invent nothing. If the input begins with a prior recap, MERGE it with the newer messages into one up-to-date handoff and carry every prior order, payment, booking and promise forward. No preamble, no sign-off: only the sections.`, words)
}

const compactionAgentRole = "compaction"

type llmSummarizer struct {
	client    chatLLM
	brain     schema.Brain
	appID     string
	sessionID string
	agentID   string
	byok      bool
	userJWT   string
	logger    *slog.Logger
	resolver  *credentials.Resolver
	secrets   appSecretGetter
	userID    string
	// customer: a conversation with one customer of a business, summarized for the agent who goes on with them.
	customer bool
	// window is the model's context window in tokens, 0 when unknown. A
	// transcript too long for it is summarized in pieces.
	window int
}

func (s *llmSummarizer) summarizeFailed(err error) {
	if s.logger == nil {
		return
	}
	s.logger.Warn("compactor: summarize degraded to truncate",
		slog.String("session_id", s.sessionID),
		slog.String("provider", s.brain.Provider),
		slog.String("model", s.brain.Model),
		slog.Bool("byok", s.byok),
		slog.Bool("user_jwt", s.userJWT != ""),
		slog.String("err", err.Error()))
}

const summarizeInstruction = "Compact the earlier conversation below into the handoff. If it begins with a prior recap, MERGE it with the newer messages into one up-to-date handoff — do not append.\n\n"

func (s *llmSummarizer) Summarize(ctx context.Context, dropped []sessionstore.Message, maxTokens int) (string, error) {
	transcript := renderTranscript(dropped)
	if strings.TrimSpace(transcript) == "" {
		err := fmt.Errorf("summarizer: empty transcript")
		s.summarizeFailed(err)
		return "", err
	}
	limit := s.transcriptLimit(maxTokens)
	if size := tokencount.NearestCount(transcript, s.brain.Model); limit <= 0 || limit > size {
		limit = size
	}
	for halved := 0; ; halved++ {
		out, err := s.summarizeWithin(ctx, dropped, transcript, limit, maxTokens)
		if err == nil || halved == maxSummaryHalvings || !contextcompact.IsContextOverflow(err) {
			return out, err
		}
		limit = max(limit/2, 1)
	}
}

const maxSummaryHalvings = 3

// summarizeWithin summarizes the transcript in pieces of at most limit tokens, each with the recap of those before.
func (s *llmSummarizer) summarizeWithin(ctx context.Context, dropped []sessionstore.Message, transcript string, limit, maxTokens int) (string, error) {
	if tokencount.NearestCount(transcript, s.brain.Model) <= limit {
		return s.complete(ctx, s.prompt(maxTokens), summarizeInstruction+transcript, maxTokens)
	}
	recap := ""
	for _, piece := range transcriptPieces(dropped, limit, s.brain.Model) {
		text := piece
		if recap != "" {
			text = "Prior recap:\n" + recap + "\n\n" + piece
		}
		out, err := s.complete(ctx, s.prompt(maxTokens), summarizeInstruction+text, maxTokens)
		if err != nil {
			return "", err
		}
		recap = out
	}
	return recap, nil
}

// transcriptLimit is how many tokens of transcript one summary call may
// carry so the call fits the model's window: room is kept for its answer, for
// the recap of the previous piece and for its instructions. 0 when the window
// is unknown.
func (s *llmSummarizer) transcriptLimit(maxTokens int) int {
	if s.window <= 0 {
		return 0
	}
	recap := min(2*maxTokens, s.window/8)
	return max(s.window-s.answerBudget(maxTokens)-recap-summaryOverheadTokens, s.window/4)
}

// answerBudget is the output of a summary call: at most a quarter of a small window, or the fixed headroom leaves so little
// room to read that one summary takes ten calls.
func (s *llmSummarizer) answerBudget(maxTokens int) int {
	budget := summaryBudget(maxTokens)
	if s.window > 0 {
		budget = min(budget, s.window/4)
	}
	return budget
}

// summaryBudget is the output allowed to a summary call: the summary's own
// bound, with headroom for a reasoning model's thinking.
func summaryBudget(maxTokens int) int {
	budget := maxTokens * summaryReasoningHeadroom
	if budget < summaryMinBudget {
		budget = summaryMinBudget
	}
	return budget
}

const summaryOverheadTokens = 2000

// transcriptPieces cuts the messages into transcripts of at most limit tokens each, keeping messages whole unless one
// alone is longer.
func transcriptPieces(msgs []sessionstore.Message, limit int, model string) []string {
	var pieces []string
	var cur strings.Builder
	size := 0
	flush := func() {
		if cur.Len() > 0 {
			pieces = append(pieces, cur.String())
			cur.Reset()
			size = 0
		}
	}
	for i := range msgs {
		one := renderTranscript(msgs[i : i+1])
		n := tokencount.NearestCount(one, model)
		for n > limit {
			flush()
			head := tokencount.Prefix(one, model, limit)
			if head == "" {
				break
			}
			pieces = append(pieces, head)
			one = one[len(head):]
			n = tokencount.NearestCount(one, model)
		}
		if size+n > limit {
			flush()
		}
		cur.WriteString(one)
		size += n
	}
	flush()
	return pieces
}

// completeFitting is complete for a text that may be longer than the model's window: it is then read in pieces, each with
// the summary of those before.
func (s *llmSummarizer) completeFitting(ctx context.Context, system, user string, maxTokens int) (string, error) {
	size := tokencount.NearestCount(user, s.brain.Model)
	limit := s.transcriptLimit(maxTokens)
	if limit <= 0 || limit > size {
		limit = size
	}
	for halved := 0; ; halved++ {
		out, err := s.completeInPieces(ctx, system, user, limit, maxTokens)
		if err == nil || halved == maxSummaryHalvings || !contextcompact.IsContextOverflow(err) {
			return out, err
		}
		limit = max(limit/2, 1)
	}
}

func (s *llmSummarizer) completeInPieces(ctx context.Context, system, user string, limit, maxTokens int) (string, error) {
	recap := ""
	for {
		piece := user
		if tokencount.NearestCount(user, s.brain.Model) > limit {
			if head := tokencount.Prefix(user, s.brain.Model, limit); head != "" {
				piece = head
			}
		}
		user = user[len(piece):]
		if recap != "" {
			piece = "Summary of what comes before, to merge into yours:\n" + recap + "\n\n" + piece
		}
		out, err := s.complete(ctx, system, piece, maxTokens)
		if err != nil || user == "" {
			return out, err
		}
		recap = out
	}
}

func (s *llmSummarizer) complete(ctx context.Context, system, user string, maxTokens int) (string, error) {
	if s.client == nil || s.brain.Provider == "" || s.brain.Model == "" {
		err := fmt.Errorf("summarizer: no summary brain configured")
		s.summarizeFailed(err)
		return "", err
	}
	var apiKey, baseURL string
	if s.byok {
		apiKey, baseURL = embeddedBrainAuth(s.brain, s.secrets, s.appID, s.userID)
		if s.resolver != nil && s.userID != "" {
			if uk, ub, ok := s.resolver.Lookup(ctx, s.userID, s.brain.Provider); ok {
				apiKey = uk
				if ub != "" {
					baseURL = ub
				}
			}
		}
	}
	budget := s.answerBudget(maxTokens)
	req := &llm.ChatRequest{
		BYOK:      s.byok,
		Provider:  s.brain.Provider,
		Model:     s.brain.Model,
		APIKey:    apiKey,
		BaseURL:   baseURL,
		UserJWT:   s.userJWT,
		MaxTokens: &budget,
		Messages: []llm.ChatMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: user},
		},
		AppID:         s.appID,
		SessionID:     s.sessionID,
		UserID:        s.userID,
		AgentID:       s.agentID,
		AgentRole:     compactionAgentRole,
		OneShot:       true,
		CorrelationID: "compact:" + s.sessionID,
	}
	resp, err := s.client.Chat(ctx, req)
	if err == nil && resp != nil {
		resp.Content = stripInlineReasoning(resp.Content)
	}
	// The limit cut the answer: what comes last in a handoff, the key facts and the open items, is missing. It is asked again
	// with more room, then shorter.
	for try := 1; try <= 2 && err == nil && resp != nil && resp.FinishReason == "length"; try++ {
		more := budget * 2
		req.MaxTokens = &more
		if try == 2 {
			req.Messages[1].Content = user + "\n\nYour last answer was cut at the length limit. Write the handoff again in at most half as many words, KEY FACTS complete."
		}
		resp, err = s.client.Chat(ctx, req)
		if err == nil && resp != nil {
			resp.Content = stripInlineReasoning(resp.Content)
		}
	}
	if err == nil && resp != nil && resp.FinishReason == "length" {
		err = fmt.Errorf("summarizer: the answer is cut at the length limit every time")
	}
	if err != nil {
		s.summarizeFailed(err)
		return "", err
	}
	if resp == nil {
		err := fmt.Errorf("summarizer: nil response")
		s.summarizeFailed(err)
		return "", err
	}
	if strings.TrimSpace(resp.Content) == "" {
		err := fmt.Errorf("summarizer: empty content (finish=%q)", resp.FinishReason)
		s.summarizeFailed(err)
		return "", err
	}
	return resp.Content, nil
}

var inlineReasoningRe = regexp.MustCompile(`(?is)<(think|thinking|reasoning)>.*?</(think|thinking|reasoning)>`)

func stripInlineReasoning(content string) string {
	out := inlineReasoningRe.ReplaceAllString(content, "")
	lower := strings.ToLower(out)
	for _, tag := range []string{"<think>", "<thinking>", "<reasoning>"} {
		if i := strings.Index(lower, tag); i >= 0 {
			out = out[:i]
			lower = lower[:i]
		}
	}
	return strings.TrimSpace(out)
}

const (
	summaryReasoningHeadroom = 4
	summaryMinBudget         = 8192
)

func renderTranscript(msgs []sessionstore.Message) string {
	names := map[string]string{}
	for i := range msgs {
		for _, p := range msgs[i].Parts {
			if p.Type == sessionstore.PartTypeToolCall && p.ToolCall != nil && p.ToolCall.ID != "" {
				names[p.ToolCall.ID] = p.ToolCall.Name
			}
		}
	}
	var b strings.Builder
	for i := range msgs {
		if line := transcriptLine(msgs[i], names); line != "" {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func transcriptLine(m sessionstore.Message, names map[string]string) string {
	if res := toolResultOf(m); res != nil {
		var b strings.Builder
		b.WriteString("tool")
		if n := names[res.ToolCallID]; n != "" {
			b.WriteString(" ")
			b.WriteString(n)
		}
		b.WriteString(" result: ")
		if res.Error != "" {
			b.WriteString("[ERROR] ")
			b.WriteString(clipStr(res.Error, 300))
			b.WriteString(" ")
		}
		b.WriteString(clipStr(strings.TrimSpace(plainText(m)), 2000))
		return strings.TrimSpace(b.String())
	}
	txt := strings.TrimSpace(plainText(m))
	calls := toolCallLines(m)
	if txt == "" && len(calls) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(m.Role)
	b.WriteString(": ")
	b.WriteString(txt)
	for _, c := range calls {
		b.WriteString("\n  → called ")
		b.WriteString(c)
	}
	return strings.TrimSpace(b.String())
}

func toolResultOf(m sessionstore.Message) *sessionstore.ToolResultSpec {
	for _, p := range m.Parts {
		if p.Type == sessionstore.PartTypeToolResult && p.ToolResult != nil {
			return p.ToolResult
		}
	}
	return nil
}

func toolCallLines(m sessionstore.Message) []string {
	var out []string
	for _, p := range m.Parts {
		if p.Type == sessionstore.PartTypeToolCall && p.ToolCall != nil && p.ToolCall.Name != "" {
			out = append(out, p.ToolCall.Name+"("+argsSummary(p.ToolCall.Args)+")")
		}
	}
	return out
}

func argsSummary(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(clipStr(fmt.Sprintf("%v", args[k]), 80))
	}
	return clipStr(b.String(), 300)
}

func clipStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func plainText(m sessionstore.Message) string {
	var parts []string
	sawPart := false
	for _, p := range m.Parts {
		switch p.Type {
		case sessionstore.PartTypeText:
			if p.Text != "" {
				parts = append(parts, p.Text)
				sawPart = true
			}
		case sessionstore.PartTypeToolResult:
			if p.ToolResult != nil {
				for _, rp := range p.ToolResult.Parts {
					if rp.Type == sessionstore.PartTypeText && rp.Text != "" {
						parts = append(parts, rp.Text)
						sawPart = true
					}
				}
			}
		case sessionstore.PartTypeToolCall:
			if p.ToolCall != nil {
				parts = append(parts, p.ToolCall.Name)
				if len(p.ToolCall.Args) > 0 {
					if raw, err := json.Marshal(p.ToolCall.Args); err == nil {
						parts = append(parts, string(raw))
					}
				}
				sawPart = true
			}
		}
	}
	if !sawPart && m.Content != "" {
		return m.Content
	}
	return strings.Join(parts, " ")
}

// readyCut is the compaction that needs no model call: a cut of the summary tree, or the summary prepared in the
// background.
func (c *contextCompactor) readyCut(snap sessionstore.SessionSnapshot, cut, treeRecap, need int, model string) (*contextcompact.Result, string) {
	var fromTree *contextcompact.Result
	if c.tree != nil {
		if r, ok := c.tree.cut(&snap, snap.Messages[cut-1].Seq, treeRecap, model); ok {
			fromTree = &r
		}
	}
	if fromTree != nil && viewTokens(snap, model)-c.tokensAfter(snap, *fromTree, model) >= need {
		return fromTree, "tree"
	}
	if c.nonBlocking {
		// The tree can be behind the conversation: the prepared summary may reach further.
		if r, ok := c.tryApplyPrepared(snap); ok && (fromTree == nil || r.CutoffSeq > fromTree.CutoffSeq) {
			return &r, "prepared"
		}
	}
	if fromTree == nil {
		return nil, ""
	}
	return fromTree, "tree"
}

// autoGainShare is the least share of the limit an automatic compaction must free. Under it, the context is back at its
// compaction point at once, and the conversation is summarized again and again for nothing.
const autoGainShare = 0.10

// leastGain is how many tokens a compaction must free to be made. One that a person or an app asks for, or that a refusal
// makes necessary, only has to free something.
func leastGain(cause contextcompact.Cause) int {
	if automatic(cause) {
		return max(int(float64(cause.Limit)*autoGainShare), 1)
	}
	return 1
}

func automatic(cause contextcompact.Cause) bool {
	switch cause.Reason {
	case contextcompact.CauseThreshold, contextcompact.CauseThresholdAtRest, contextcompact.CauseModelChange:
		return true
	}
	return false
}

// summaryRetryAfter is how long a session whose summary failed waits before the model is asked again while its next
// request still fits: a turn must not pay for the same outage at each step.
const summaryRetryAfter = time.Minute

// owedMessages are those an earlier compaction cut without a summary and that still wait for one. They are read from the
// session's log: the next recap speaks of them, or they are out of the conversation for good.
func (c *contextCompactor) owedMessages(ctx context.Context, sessionID string, snap sessionstore.SessionSnapshot) []sessionstore.Message {
	cc := snap.ContextCompaction
	if cc == nil || !cc.Recover {
		return nil
	}
	_ = c.store.FlushSession(ctx, sessionID)
	full, err := c.store.Transcript(sessionID)
	if err != nil && len(full) == 0 {
		return nil
	}
	var owed []sessionstore.Message
	for i := range full {
		if full[i].Seq > cc.SummarizedSeq && full[i].Seq <= cc.CutoffSeq {
			owed = append(owed, full[i])
		}
	}
	return owed
}

// recapWithoutSummary is what the model goes on with when messages are cut without a summary of their own: the recap of the
// compactions before, and the beginning of what the user said since. It returns up to which message that recap goes; the
// others are summarized later, from the session's log.
func (c *contextCompactor) recapWithoutSummary(ctx context.Context, res *contextcompact.Result, snap sessionstore.SessionSnapshot, maxTokens int, model string) uint64 {
	upTo, earlier := uint64(0), ""
	if prev := snap.ContextCompaction; prev != nil {
		if upTo = prev.SummarizedUpTo(); upTo > 0 {
			earlier = prev.Summary
		}
	}
	owed := c.owedMessages(ctx, snap.SessionID, snap)
	for i := range snap.Messages {
		if snap.Messages[i].Seq <= res.CutoffSeq {
			owed = append(owed, snap.Messages[i])
		}
	}
	res.Summary = contextcompact.RecapWithNotes(earlier, owed, maxTokens, model)
	return upTo
}

func (c *contextCompactor) notWorthIt(sessionID string, cause contextcompact.Cause, need int, why string) {
	if c.logger == nil {
		return
	}
	c.logger.Info("compactor: nothing compacted, it would free too little",
		slog.String("session_id", sessionID), slog.String("why", why), slog.String("reason", cause.Reason),
		slog.Int("measured", cause.Measured), slog.Int("trigger", cause.Trigger), slog.Int("limit", cause.Limit),
		slog.Int("must_free", need))
}

// closeUnapplied ends a compaction that was announced and changed nothing.
func (c *contextCompactor) closeUnapplied(ctx context.Context, snap sessionstore.SessionSnapshot, cause contextcompact.Cause, outcome string, before int) error {
	_, err := c.store.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventContextCompacted,
		SessionID: snap.SessionID,
		AppID:     snap.AppID,
		UserID:    snap.UserID,
		CtxCompact: withCause(cause, sessionstore.ContextCompactPayload{
			Strategy:     outcome,
			TokensBefore: before,
		}),
	})
	return err
}

func (c *contextCompactor) pinsOf(snap sessionstore.SessionSnapshot, res contextcompact.Result) []uint64 {
	if !c.pin || res.CutoffSeq == 0 {
		return nil
	}
	cut := 0
	for cut < len(snap.Messages) && snap.Messages[cut].Seq <= res.CutoffSeq {
		cut++
	}
	return contextcompact.SelectPins(snap.Messages, cut, c.userReserve)
}

// viewTokens is the size of the session's messages in the model's view, the recap of the last compaction included.
func viewTokens(snap sessionstore.SessionSnapshot, model string) int {
	cc := snap.ContextCompaction
	if cc == nil || cc.CutoffSeq == 0 {
		return messageTokens(snap.Messages, model)
	}
	recap, _ := contextcompact.EffectiveSummary(snap)
	return messageTokens(contextcompact.ApplyViewPinned(snap.Messages, cc.CutoffSeq, recap, cc.PinnedSeqs), model)
}

// tokensAfter is that size once res is applied.
func (c *contextCompactor) tokensAfter(snap sessionstore.SessionSnapshot, res contextcompact.Result, model string) int {
	if res.CutoffSeq == 0 {
		return viewTokens(snap, model)
	}
	return messageTokens(contextcompact.ApplyViewPinned(snap.Messages, res.CutoffSeq, res.Summary, c.pinsOf(snap, res)), model)
}

func (c *contextCompactor) cutoffOf(sessionID string) uint64 {
	st, err := c.store.State(sessionID)
	if err != nil || st == nil {
		return 0
	}
	if cc := st.Snapshot().ContextCompaction; cc != nil {
		return cc.CutoffSeq
	}
	return 0
}

// causeOf is why this compaction fires. The sizes its caller did not give are the session's own.
func (c *contextCompactor) causeOf(ctx context.Context, snap sessionstore.SessionSnapshot, cfg *schema.ContextConfig, brain schema.Brain) contextcompact.Cause {
	cause := contextcompact.CauseOf(ctx)
	if cause.Measured == 0 {
		cause.Measured = snap.ContextTokens
	}
	if window := c.windowOf(brain, cfg, snap); window > 0 {
		if cause.Trigger == 0 {
			cause.Trigger = contextBudgetPoint(cfg, brain, window)
		}
		if cause.Limit == 0 {
			cause.Limit = contextLimit(cfg, window)
		}
	}
	return cause
}

func withCause(c contextcompact.Cause, p sessionstore.ContextCompactPayload) *sessionstore.ContextCompactPayload {
	p.Reason, p.MeasuredTokens, p.TriggerTokens, p.LimitTokens, p.ProviderTokens = c.Reason, c.Measured, c.Trigger, c.Limit, c.Provider
	return &p
}

// messageTokens is the size of messages for model: their stored count when it was made for it, and otherwise their text
// counted now. A message nobody had counted yet, the recap first, weighed 0.
func messageTokens(msgs []sessionstore.Message, model string) int {
	total := 0
	for i := range msgs {
		total += contextcompact.MessageTokens(&msgs[i], model)
	}
	return total
}

type appSecretGetter interface {
	GetForUser(userID, appID, key string) (string, bool)
}

var appSecretRef = regexp.MustCompile(`^\{\{\s*secret\.([A-Za-z0-9_]+)\s*\}\}$`)

func embeddedBrainAuth(b schema.Brain, secrets appSecretGetter, appID, userID string) (apiKey, baseURL string) {
	if s, ok := b.Config["api_key"].(string); ok && s != "" {
		apiKey = s
	}
	if apiKey == "" {
		if s, ok := b.Credential.(string); ok && s != "" {
			apiKey = s
		} else if m, ok := b.Credential.(map[string]any); ok {
			if s, ok := m["api_key"].(string); ok && s != "" {
				apiKey = s
			}
		}
	}
	if ref := appSecretRef.FindStringSubmatch(strings.TrimSpace(apiKey)); ref != nil {
		apiKey = ""
		if secrets != nil && userID != "" {
			apiKey, _ = secrets.GetForUser(userID, appID, ref[1])
		}
	} else if strings.HasPrefix(apiKey, "{{") && strings.HasSuffix(apiKey, "}}") {
		apiKey = ""
	}
	if s, ok := b.Config["base_url"].(string); ok && s != "" {
		baseURL = s
	}
	return apiKey, baseURL
}
