package meta

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/injection"
	"github.com/tidert/tidert/runtime/pkg/exactjson"
	"github.com/tidert/tidert/runtime/pkg/harness/jsonrepair"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

type MetaDispatcher struct {
	// IndexLookup returns the tool index of an agent for one user: search, get_tool and execute_tool only ever see the
	// tools that user may reach.
	IndexLookup func(appID, agentID, userID string) *index.ToolIndex

	LocalizeNames func(sessionID, text string) string

	Inner runtime.ToolDispatcher

	// Replay answers a replayed conversation's tool calls from its recording.
	// Nil unless the daemon enables replays.
	Replay runtime.ToolReplayer

	BrowsePageSize int

	AskUser AskUserBridge

	// ClientTools runs ui.client_tools in the app's web interface. Nil = not wired.
	ClientTools ClientToolBridge
	// Functions runs the app's own code (functions/). Nil = not wired.
	Functions FunctionBridge

	Background BackgroundManager

	Agents AgentManager

	// ModeSwitch performs an agent-initiated mode change (change_mode tool).
	// Nil unless the app sets runtime.agent_can_switch_mode.
	ModeSwitch ModeSwitcher

	// SessionEvents lets the wait tool block until a meaningful session event
	// arrives (sub-agent done, background terminal, user message) or a timeout.
	SessionEvents EventWaiter

	KV AgentKVStore

	// KnowledgeSearch resolves the caller's granted KBs server-side and searches
	// them (workspace-isolated). Nil = knowledge search unavailable.
	KnowledgeSearch KnowledgeSearcher

	KnowledgeScopes func(sessionID string) []string

	IdentityResolver func(ctx context.Context, userID, handle string) (appID, agentID string, err error)

	CoordinatorLookup func(appID, agentID string) bool

	// DelegateAllowedLookup reports whether callerID may spawn targetID -
	// i.e. targetID is in callerID's declared delegate_to. Nil or false
	// denies, same fail-closed default as CoordinatorLookup.
	DelegateAllowedLookup func(appID, callerID, targetID string) bool

	Memory MemoryWriter

	History *HistoryRecall

	Progress func(ctx context.Context, ev sessionstore.Event)

	SkillLoader SkillLoader

	AppCaller AppCaller

	// AgentMessenger backs the ask_agent / reply tools (inter-agent messaging).
	// Nil = unavailable; the tools are opt-in per app and workspace-isolated.
	AgentMessenger AgentMessenger

	// WebBaseURL is the browser-facing front origin (e.g. https://app.example.com),
	// used to return an absolute, clickable session link from ask_agent. Empty →
	// a relative link is returned instead.
	WebBaseURL string

	Gate SubToolGate

	Logger *slog.Logger
}

// CallAppWired reports false on purpose: call_app is hidden. It was injected
// into EVERY agent's toolset whenever an AppCaller was wired (daemon-wide), which
// confused agents for little value. Returning false stops it being offered
// anywhere; the dispatch case below stays so it can be re-enabled by restoring
// `return m != nil && m.AppCaller != nil`. See also its Internal flag in the
// catalog (system_modules.go).
func (m *MetaDispatcher) CallAppWired() bool  { return false }
func (m *MetaDispatcher) AskUserWired() bool  { return m != nil && m.AskUser != nil }
func (m *MetaDispatcher) UseSkillWired() bool { return m != nil && m.SkillLoader != nil }

type SubToolGate interface {
	GateSubTool(ctx context.Context, inv runtime.ToolInvocation) *runtime.ToolOutcome
}

func (m *MetaDispatcher) gateTarget(ctx context.Context, target runtime.ToolInvocation) *runtime.ToolOutcome {
	if m.Gate == nil {
		return nil
	}
	return m.Gate.GateSubTool(ctx, target)
}

func (m *MetaDispatcher) resolveIndex(call runtime.ToolInvocation) *index.ToolIndex {
	if m == nil || m.IndexLookup == nil {
		return nil
	}
	return m.IndexLookup(call.AppID, call.AgentID, call.UserID)
}

func (m *MetaDispatcher) IndexFQNs(appID, agentID, userID string) []string {
	if m == nil || m.IndexLookup == nil {
		return nil
	}
	idx := m.IndexLookup(appID, agentID, userID)
	if idx == nil {
		return nil
	}
	return idx.FQNList()
}

func (m *MetaDispatcher) ResolveToolName(appID, agentID, userID, name string) string {
	canonical := ResolveAlias(Canonicalize(name))
	if strings.Contains(canonical, ".") || m == nil || m.IndexLookup == nil {
		return canonical
	}
	idx := m.IndexLookup(appID, agentID, userID)
	if idx == nil {
		return canonical
	}
	fqns := idx.FQNList()
	canonical = toolname.QualifyBareName(canonical, fqns)
	if !strings.Contains(canonical, ".") {
		canonical = toolname.ResolveMangled(canonical, fqns)
	}
	return canonical
}

const DefaultBrowsePageSize = 20

func (m *MetaDispatcher) Dispatch(ctx context.Context, call runtime.ToolInvocation) (out runtime.ToolOutcome) {
	defer func() {
		if r := recover(); r != nil {
			logger := m.Logger
			if logger == nil {
				logger = slog.Default()
			}
			logger.Error("tool dispatch panicked (recovered)",
				slog.String("tool", call.Name),
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())))
			out = runtime.ToolOutcome{
				Status: "errored",
				Error:  fmt.Sprintf("tool=%s: internal error (panic recovered): %v", call.Name, r),
			}
		}
	}()
	canonical := ResolveAlias(Canonicalize(call.Name))
	if !strings.Contains(canonical, ".") {
		if idx := m.resolveIndex(call); idx != nil {
			fqns := idx.FQNList()
			canonical = toolname.QualifyBareName(canonical, fqns)
			if !strings.Contains(canonical, ".") {
				canonical = toolname.ResolveMangled(canonical, fqns)
			}
		}
	}

	if m.Replay != nil && m.Replay.Active(call.SessionID) && replayed(canonical) {
		if live, ok := m.Replay.(runtime.LiveToolReplayer); ok && live.Live(call.SessionID) && !needsThePerson(canonical) {
			out := m.run(ctx, canonical, call)
			live.Observe(call.SessionID, canonical, call.Args, out)
			return out
		}
		if out, ok := m.Replay.Replay(call.SessionID, canonical, call.Args); ok {
			return out
		}
	}
	return m.run(ctx, canonical, call)
}

func (m *MetaDispatcher) run(ctx context.Context, canonical string, call runtime.ToolInvocation) runtime.ToolOutcome {
	if name, ok := toolname.ClientToolName(canonical); ok {
		return m.handleClientTool(ctx, name, call)
	}
	if name, ok := toolname.FunctionToolName(canonical); ok {
		return m.handleFunction(ctx, name, call)
	}
	if IsContextBuilderMeta(canonical) {
		return m.dispatchMetaTool(ctx, canonical, call)
	}
	if IsMemoryTool(canonical) {
		return m.dispatchMemoryTool(ctx, canonical, call)
	}
	if IsAgentSpawnTool(canonical) {
		return m.handleAgent(ctx, call)
	}
	if IsKnowledgeTool(canonical) {
		return m.handleKnowledge(ctx, call)
	}
	if canonical == "kv" || strings.HasSuffix(canonical, ".kv") {
		return m.handleKV(call)
	}

	if m.Inner == nil {
		return runtime.ToolOutcome{
			Status: "errored",
			Error:  "tool dispatcher not wired (tool=" + canonical + ")",
		}
	}
	canonicalCall := call
	canonicalCall.Name = canonical
	out := m.Inner.Dispatch(ctx, canonicalCall)
	if _, asks := out.Metadata[pkgmodule.InputRequired]; asks {
		return m.answerTheTool(ctx, canonicalCall, out)
	}
	return out
}

func (m *MetaDispatcher) dispatchMetaTool(ctx context.Context, canonical string, call runtime.ToolInvocation) runtime.ToolOutcome {
	action := canonical[len("context_builder."):]
	switch action {
	case "search_tools":
		return m.handleSearchTools(ctx, m.resolveIndex(call), call.Args)
	case "get_tool":
		return m.handleGetTool(m.resolveIndex(call), call.Args)
	case "execute_tool":
		return m.handleExecuteTool(ctx, call)
	case "list_categories":
		return m.handleListCategories(m.resolveIndex(call))
	case "browse_category":
		return m.handleBrowseCategory(m.resolveIndex(call), call.Args)
	case "run_parallel":
		return m.handleRunParallel(ctx, call)
	case "ask_user":
		return m.handleAskUser(ctx, call)
	case "request_connection":
		return m.handleRequestConnection(ctx, call)
	case "request_secret":
		return m.handleRequestSecret(ctx, call)
	case "report_problem":
		return handleReportProblem(call)
	case "background_run":
		return m.handleBackgroundRun(ctx, call)
	case "use_skill":
		return m.handleUseSkill(ctx, call)
	case "call_app":
		return m.handleCallApp(ctx, call)
	case "ask_agent":
		return m.handleAskAgent(ctx, call)
	case "check_agent":
		return m.handleCheckAgent(ctx, call)
	case "list_agent_sessions":
		return m.handleListAgentSessions(ctx, call)
	case "list_agents":
		return m.handleListAgents(ctx, call)
	case "attach_file":
		return m.handleAttachFile(ctx, call)
	case "cancel_agent":
		return m.handleCancelAgent(ctx, call)
	case "reply":
		return m.handleReply(ctx, call)
	case "change_mode":
		return m.handleChangeMode(ctx, call)
	case "wait":
		return m.handleWait(ctx, call)
	default:
		return errored("unknown meta-tool: " + action)
	}
}

func (m *MetaDispatcher) dispatchMemoryTool(ctx context.Context, canonical string, call runtime.ToolInvocation) runtime.ToolOutcome {
	switch canonical[len("memory."):] {
	case "set_goal":
		return m.handleSetGoal(ctx, call)
	case "remember":
		return m.handleRemember(ctx, call)
	case "task_create":
		return m.handleTaskCreate(ctx, call)
	case "task_update":
		return m.handleTaskUpdate(ctx, call)
	case "search_history":
		return m.handleSearchHistory(ctx, call)
	case "read_history":
		return m.handleReadHistory(ctx, call)
	default:
		return errored("unknown memory tool: " + canonical)
	}
}

func (m *MetaDispatcher) handleSearchTools(ctx context.Context, idx *index.ToolIndex, args map[string]any) runtime.ToolOutcome {
	if idx == nil {
		return errored("tool index unavailable")
	}
	query, _ := args["query"].(string)
	if query == "" {
		if cat, _ := args["category"].(string); cat != "" {
			return m.handleBrowseCategory(idx, args)
		}
		return m.handleListCategories(idx)
	}
	// A model searching for a direct primitive by name (e.g. "ask_user") gets a
	// straight answer telling it to call the tool it already holds, instead of
	// unrelated catalog hits it then reads as "the tool doesn't exist".
	if g := directPrimitiveGuide(idx, query); g != nil {
		return jsonOutcome(map[string]any{"hits": []map[string]any{g}})
	}
	if n := runtime.SearchesStopped(ctx); n > 0 && !idx.NamesTool(query) {
		return stoppedSearch(n)
	}
	limit := intArg(args, "limit", 5)
	if limit < 1 {
		limit = 5
	}
	if limit > 200 {
		limit = 200
	}
	scope, _ := args["category"].(string)
	maxRisk, _ := args["max_risk"].(string)
	detail, _ := args["detail"].(bool)

	// Always over-fetch beyond the display limit so we can tell the model whether
	// MORE matches exist. Without this it only ever sees `limit` hits and may
	// wrongly conclude those are ALL its tools — then stop, or flail re-searching.
	fetch := limit * 6
	if fetch < 50 {
		fetch = 50
	}
	results, info := idx.SearchWithInfo(ctx, query, fetch)

	hits := make([]map[string]any, 0, limit)
	var also []map[string]any
	var loaded []string // tools of the window the agent already has in its list
	matched := 0        // total VISIBLE matches seen (may exceed what we return)
	for _, r := range results {
		t := r.Tool
		if t == nil {
			continue
		}
		if scope != "" && t.Module != scope {
			continue
		}
		if maxRisk != "" && riskRank(string(t.RiskLevel)) > riskRank(maxRisk) {
			continue
		}
		matched++
		// A tool already in the agent's list takes no place among the results: it is named, so the agent calls it
		// instead of concluding it is missing.
		if idx.Focused && runtime.ToolOffered(ctx, t.FQN) {
			if matched <= limit {
				loaded = append(loaded, t.FQN)
			}
			continue
		}
		if len(hits) >= limit {
			// Past the display window: the next ones by name and a line, so a right tool ranked just below the
			// window is still seen. Measured on agent searches: the right tool is in the first 4 results 81.5% of
			// the time, in the first 12 93.2%.
			if idx.Focused && len(also) < AlsoConsider {
				also = append(also, map[string]any{"name": t.FQN, "about": firstSentence(t.Description)})
			}
			continue // counted for has_more, but past the display window
		}
		hit := map[string]any{
			"name":        t.FQN,
			"description": t.Description,
			"risk_level":  string(t.RiskLevel),
			"score":       r.Score,
		}
		if idx.Focused {
			hit["parameters"] = injection.ParametersOf(t)
		}
		if detail {
			hit["params"] = toolParamMaps(t)
			hit["irreversible"] = t.Irreversible
			if len(t.Tags) > 0 {
				hit["tags"] = t.Tags
			}
			if len(t.Aliases) > 0 {
				hit["aliases"] = t.Aliases
			}
		}
		hits = append(hits, hit)
	}

	// total_tools: how many tools this agent has in ALL — so 5 hits are never
	// mistaken for "these are all my tools".
	total := 0
	for _, it := range idx.Tools {
		if it != nil {
			total++
		}
	}

	out := map[string]any{
		"hits":        hits,
		"returned":    len(hits),
		"total_tools": total,
	}
	if matched > len(hits) {
		out["has_more"] = true
	}
	if idx.Focused {
		delete(out, "has_more")
		note := "From your next step these tools are in your list: call them directly by name, with their parameters as an object. execute_tool also runs them."
		if len(loaded) > 0 {
			out["already_in_your_list"] = loaded
			note = "The tools in `already_in_your_list` also match and you have them now: call them directly if one fits. " + note
		}
		if len(also) > 0 {
			out["also"] = also
			note += " `also` lists the next closest tools: search one by its name to get its parameters."
		}
		note += " If none of them does what you need, search once more describing the result you want; if that finds nothing either, no tool does it: tell the user plainly."
		out["note"] = note
		return withSearchInfo(jsonOutcome(out), info)
	}
	note := "Ranked matches, not your full toolset. To see more: raise `limit`, refine `query`, or call list_categories / browse_category."
	if detail {
		note = "params included — call these tools directly with the shown parameters (no get_tool needed). " + note
	}
	out["note"] = note
	return withSearchInfo(jsonOutcome(out), info)
}

// stoppedSearch answers a search made after tool_focus.max_idle_searches others led to no call.
func stoppedSearch(searches int) runtime.ToolOutcome {
	return withSearchInfo(jsonOutcome(map[string]any{
		"hits":             []any{},
		"searches_stopped": true,
		"note": fmt.Sprintf("Not searched: your last %d searches of this turn led you to call none of the tools they found, so no tool does this job. "+
			"Do not search with other words. If a tool you already have or already found does part of it, call that one; else tell the user plainly what cannot be done. "+
			"A search with a tool's exact name still works.", searches),
	}), index.SearchInfo{Ranking: "stopped"})
}

// withSearchInfo records on the outcome how the search was ranked, for the trace (never shown to the agent).
func withSearchInfo(o runtime.ToolOutcome, info index.SearchInfo) runtime.ToolOutcome {
	if info.Ranking == "" {
		return o
	}
	o.Metadata = map[string]any{"search_ranking": info.Ranking}
	if info.Decision != "" {
		o.Metadata["search_decision"] = info.Decision
		o.Metadata["search_decision_ms"] = info.DecisionMs
	}
	return o
}

// AlsoConsider is how many tools past the search window are listed by name and one line.
var AlsoConsider = 7

// firstSentence is the first sentence of a tool description, at most 160 characters.
func firstSentence(desc string) string {
	desc = strings.TrimSpace(desc)
	if i := strings.Index(desc, ". "); i >= 0 {
		desc = desc[:i+1]
	}
	if r := []rune(desc); len(r) > 160 {
		desc = string(r[:157]) + "..."
	}
	return desc
}

// directPrimitiveGuide catches a weak model that SEARCHES for a tool it can
// already call — ask_user, use_skill, call_app, or the meta-tools themselves.
// search_tools only lists discoverable module/connector tools, so a search for
// a direct primitive returns unrelated hits; the model then concludes the tool
// "isn't available" and hallucinates its absence instead of just calling it.
// When the query clearly names such a primitive AND it is actually available to
// this app, we return a single hit that tells the model to call it directly —
// closing that failure loop without touching the discovery mechanism.
func directPrimitiveGuide(idx *index.ToolIndex, query string) map[string]any {
	q := strings.ToLower(strings.TrimSpace(query))
	q = strings.Trim(q, "\"'`()")
	q = strings.TrimSuffix(q, "()")
	q = strings.ReplaceAll(q, " ", "_")
	q = strings.ReplaceAll(q, "-", "_")
	if i := strings.LastIndexAny(q, ".:"); i >= 0 {
		q = q[i+1:]
	}
	q = strings.TrimPrefix(q, "context_builder__")
	q = strings.TrimPrefix(q, "context_builder_")
	for strings.Contains(q, "__") {
		q = strings.ReplaceAll(q, "__", "_")
	}
	if q == "" {
		return nil
	}
	fqn := "context_builder." + q
	if !IsContextBuilderMeta(fqn) {
		return nil
	}
	// The always-on meta-tools are callable even when they are not indexed; the
	// GRANTED primitives (ask_user / use_skill / call_app) are only real when
	// actually injected — MergeExtra puts them in the index, so require that,
	// otherwise we'd wrongly claim a tool the app was never granted.
	switch q {
	case "search_tools", "get_tool", "execute_tool", "list_categories",
		"browse_category", "run_parallel", "background_run":
		// always available
	default:
		if idx == nil {
			return nil
		}
		if _, ok := idx.Tools[fqn]; !ok {
			return nil
		}
	}
	return map[string]any{
		"name": fqn,
		"description": "DIRECT tool — it is already in your tool list. Call `" + q +
			"` directly with its parameters. Do not search for it: search_tools only " +
			"lists discoverable module/connector tools, never the primitives you already hold.",
		"direct": true,
	}
}

func riskRank(r string) int {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "low":
		return 1
	case "high":
		return 3
	default:
		return 2
	}
}

func toolParamMaps(t *index.IndexedTool) []map[string]any {
	params := make([]map[string]any, 0, len(t.Params))
	for _, p := range t.Params {
		params = append(params, map[string]any{
			"name":        p.Name,
			"type":        p.Type,
			"description": p.Description,
			"required":    p.Required,
			"default":     p.Default,
		})
	}
	return params
}

func intArg(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

func (m *MetaDispatcher) handleGetTool(idx *index.ToolIndex, args map[string]any) runtime.ToolOutcome {
	if idx == nil {
		return errored("tool index unavailable")
	}
	name, _ := args["name"].(string)
	if name == "" {
		return errored("get_tool: 'name' is required")
	}
	canonical := ResolveAlias(Canonicalize(name))
	if !strings.Contains(canonical, ".") {
		fqns := idx.FQNList()
		canonical = toolname.QualifyBareName(canonical, fqns)
		if !strings.Contains(canonical, ".") {
			canonical = toolname.ResolveMangled(canonical, fqns)
		}
	}
	t := idx.Get(canonical)
	if t == nil {
		return errored("tool not found: " + canonical)
	}
	return jsonOutcome(map[string]any{
		"name":         t.FQN,
		"description":  t.Description,
		"params":       toolParamMaps(t),
		"risk_level":   string(t.RiskLevel),
		"irreversible": t.Irreversible,
		"tags":         t.Tags,
		"aliases":      t.Aliases,
		"permissions":  t.Permissions,
	})
}

func (m *MetaDispatcher) handleExecuteTool(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	name, _ := call.Args["name"].(string)
	if name == "" {
		return errored("execute_tool: 'name' is required")
	}

	params, perr := extractExecuteToolParams(call.Args)
	if perr != nil {
		return errored(fmt.Sprintf(
			"execute_tool: `params` for %q is not valid JSON — %s. Resend `params` as a JSON object (NOT a stringified blob); for a large value, verify every quote inside it is escaped.",
			name, perr.Error()))
	}

	target := runtime.ToolInvocation{
		CallID:     call.CallID,
		Name:       ResolveAlias(Canonicalize(name)),
		Args:       params,
		AppID:      call.AppID,
		AgentID:    call.AgentID,
		UserID:     call.UserID,
		SessionID:  call.SessionID,
		AgentRunID: call.AgentRunID,
		UserJWT:    call.UserJWT,
	}
	if !strings.Contains(target.Name, ".") {
		if idx := m.resolveIndex(call); idx != nil {
			fqns := idx.FQNList()
			target.Name = toolname.QualifyBareName(target.Name, fqns)
			if !strings.Contains(target.Name, ".") {
				target.Name = toolname.ResolveMangled(target.Name, fqns)
			}
		}
	}
	unknown := unknownTarget(ctx, target.Name, m.resolveIndex(call))
	if blocked := m.gateTarget(ctx, target); blocked != nil {
		if unknown != "" && strings.Contains(blocked.Error, "tool spec unavailable") {
			return errored(unknown)
		}
		return *blocked
	}
	if unknown != "" {
		return errored(unknown)
	}
	out := m.Dispatch(ctx, target)
	if out.Status == "errored" {
		out.Error = appendParamSchema(out.Error, target.Name, m.resolveIndex(call))
	}
	return out
}

// unknownTarget says that execute_tool was asked for a tool the agent does not have, with the closest ones it has, or
// "" when the tool exists or no index can tell. The policy gates only knew that the tool had no spec ("cannot assess
// risk_level"): a model that called a made-up tool ("noop" to finish, "none") got a refusal that told it nothing.
func unknownTarget(ctx context.Context, name string, idx *index.ToolIndex) string {
	if idx == nil || strings.HasPrefix(name, "context_builder.") || strings.HasPrefix(name, "memory.") || idx.Get(Canonicalize(name)) != nil {
		return ""
	}
	query := name
	if i := strings.LastIndex(query, "."); i >= 0 {
		query = query[i+1:]
	}
	var close []string
	seen := map[string]bool{}
	for _, fqn := range idx.FQNList() {
		last := fqn
		if i := strings.LastIndex(last, "."); i >= 0 {
			last = last[i+1:]
		}
		if editDistance(strings.ToLower(last), strings.ToLower(query)) <= 2 && len(close) < 5 {
			close = append(close, fqn)
			seen[fqn] = true
		}
	}
	found, _ := idx.SearchWithInfo(ctx, strings.ReplaceAll(query, "_", " "), 5)
	for _, r := range found {
		if !seen[r.Tool.FQN] && len(close) < 5 {
			close = append(close, r.Tool.FQN)
		}
	}
	msg := fmt.Sprintf("execute_tool: there is no tool named %q.", name)
	if len(close) > 0 {
		msg += " Closest tools: " + strings.Join(close, ", ") + "."
	}
	return msg + " Call search_tools to find the one that does what you need. No tool is needed to finish or to do nothing: answer in text."
}

// editDistance is the number of single-letter edits from a to b.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func appendParamSchema(errMsg, fqn string, idx *index.ToolIndex) string {
	if idx == nil || !looksLikeParamError(errMsg) {
		return errMsg
	}
	t := idx.Get(Canonicalize(fqn))
	if t == nil || len(t.Params) == 0 {
		return errMsg
	}
	parts := make([]string, 0, len(t.Params))
	for _, p := range t.Params {
		s := p.Name + " (" + p.Type
		if p.Required {
			s += ", required"
		}
		parts = append(parts, s+")")
	}
	return errMsg + "\n" + fqn + " params: " + strings.Join(parts, ", ")
}

func looksLikeParamError(msg string) bool {
	for _, kw := range []string{"must not be empty", "required", "no edit locator"} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

type paramParseError struct{ detail string }

func (e *paramParseError) Error() string { return e.detail }

func coerceParams(v any) (map[string]any, error) {
	switch t := v.(type) {
	case map[string]any:
		return t, nil
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return nil, nil
		}
		m, err := exactjson.Object([]byte(s))
		if err == nil {
			return m, nil
		}
		if repaired := jsonrepair.Strings(s); repaired != s {
			if rm, err := exactjson.Object([]byte(repaired)); err == nil {
				return rm, nil
			}
		}
		if rm, ok := withoutExtraClosers(s); ok {
			return rm, nil
		}
		return nil, &paramParseError{detail: describeJSONError(s, err)}
	}
	return nil, nil
}

func withoutExtraClosers(s string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	var m map[string]any
	if dec.Decode(&m) != nil || m == nil {
		return nil, false
	}
	rest := strings.TrimSpace(s[dec.InputOffset():])
	if rest == "" || strings.Trim(rest, "}] \t\r\n") != "" {
		return nil, false
	}
	return m, true
}

func coerceParamMap(v any) map[string]any {
	m, _ := coerceParams(v)
	return m
}

func describeJSONError(s string, err error) string {
	off := -1
	if se, ok := err.(*json.SyntaxError); ok {
		off = int(se.Offset)
	} else if ute, ok := err.(*json.UnmarshalTypeError); ok {
		off = int(ute.Offset)
	}
	if off < 0 {
		return err.Error()
	}
	if off > len(s) {
		off = len(s)
	}
	lo, hi := off-28, off+28
	if lo < 0 {
		lo = 0
	}
	if hi > len(s) {
		hi = len(s)
	}
	return fmt.Sprintf("%s (at byte %d of %d, near: %q)", err.Error(), off, len(s), s[lo:hi])
}

func extractExecuteToolParams(args map[string]any) (map[string]any, error) {
	for _, key := range []string{"params", "arguments", "args"} {
		v, ok := args[key]
		if !ok {
			continue
		}
		m, err := coerceParams(v)
		if err != nil {
			return nil, err
		}
		if m != nil {
			return m, nil
		}
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		switch k {
		case "name", "params", "arguments", "args":
			continue
		default:
			out[k] = v
		}
	}
	return out, nil
}

func (m *MetaDispatcher) handleListCategories(idx *index.ToolIndex) runtime.ToolOutcome {
	if idx == nil {
		return jsonOutcome(map[string]any{"categories": []any{}})
	}
	cats := idx.CategoryList()
	out := make([]map[string]any, 0, len(cats))
	for _, c := range cats {
		out = append(out, map[string]any{
			"name":       c,
			"tool_count": len(idx.Categories[c]),
		})
	}
	return jsonOutcome(map[string]any{"categories": out})
}

func (m *MetaDispatcher) handleBrowseCategory(idx *index.ToolIndex, args map[string]any) runtime.ToolOutcome {
	if idx == nil {
		return errored("tool index unavailable")
	}
	category, _ := args["category"].(string)
	if category == "" {
		return errored("browse_category: 'category' is required")
	}
	page := 1
	if v, ok := args["page"].(float64); ok {
		page = int(v)
	} else if v, ok := args["page"].(int); ok {
		page = v
	}
	if page < 1 {
		page = 1
	}
	pageSize := m.BrowsePageSize
	if pageSize <= 0 {
		pageSize = DefaultBrowsePageSize
	}

	fqns, ok := idx.Categories[category]
	if !ok {
		return errored("category not found: " + category)
	}
	if maxPage := len(fqns)/pageSize + 2; page > maxPage {
		page = maxPage
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if start >= len(fqns) {
		return jsonOutcome(map[string]any{
			"category":  category,
			"page":      page,
			"page_size": pageSize,
			"total":     len(fqns),
			"tools":     []any{},
		})
	}
	if end > len(fqns) {
		end = len(fqns)
	}
	tools := make([]map[string]any, 0, end-start)
	for _, fqn := range fqns[start:end] {
		t := idx.Get(fqn)
		if t == nil {
			continue
		}
		tools = append(tools, map[string]any{
			"name":        t.FQN,
			"description": t.Description,
			"risk_level":  string(t.RiskLevel),
		})
	}
	return jsonOutcome(map[string]any{
		"category":  category,
		"page":      page,
		"page_size": pageSize,
		"total":     len(fqns),
		"tools":     tools,
	})
}

func errored(msg string) runtime.ToolOutcome {
	return runtime.ToolOutcome{
		Status: "errored",
		Error:  msg,
	}
}

func jsonOutcome(obj map[string]any) runtime.ToolOutcome {
	b, err := json.Marshal(obj)
	if err != nil {
		return errored(fmt.Sprintf("marshal failed: %v", err))
	}
	return runtime.ToolOutcome{
		Status: "completed",
		Parts: []sessionstore.MessagePart{{
			Type: sessionstore.PartTypeText,
			Text: string(b),
		}},
	}
}

// needsThePerson says whether a tool waits on the person or their device:
// a live replay still answers it from the recording, since nobody is there.
func needsThePerson(canonical string) bool {
	if _, ok := toolname.ClientToolName(canonical); ok {
		return true
	}
	switch strings.TrimPrefix(canonical, "context_builder.") {
	case "ask_user", "request_connection", "request_secret", "attach_file", "reply":
		return IsContextBuilderMeta(canonical)
	}
	return false
}

// replayed says whether a replay answers this tool from the recording. Tools
// that act outside the conversation (connectors, app functions, the client,
// questions to the person) are answered from it; the runtime's own means of
// finding tools, remembering and delegating run for real, so the replay tests
// them.
func replayed(canonical string) bool {
	if IsContextBuilderMeta(canonical) {
		switch canonical[len("context_builder."):] {
		case "ask_user", "request_connection", "request_secret", "call_app", "attach_file", "reply":
			return true
		}
		return false
	}
	return !IsMemoryTool(canonical) && !IsAgentSpawnTool(canonical) && canonical != "kv" && !strings.HasSuffix(canonical, ".kv")
}
