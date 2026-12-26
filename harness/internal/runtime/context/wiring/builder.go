package wiring

import (
	"context"
	"fmt"
	"hash/maphash"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/embeddings"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/injection"
	"github.com/tidert/tidert/harness/internal/runtime/context/prompt"
	"github.com/tidert/tidert/runtime/pkg/harness"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	domainmodule "github.com/tidert/tidert/runtime/pkg/harness/module"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	rtskills "github.com/tidert/tidert/runtime/pkg/harness/skills"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

type ModuleActions interface {
	ForModules(moduleIDs []string) []policy.AvailableAction
}

type Builder struct {
	Contributors PromptContributors

	Actions AvailableActions

	// Connectors is the single runtime source of connector tools (the Connector
	// Hub): resolved live and merged per turn.
	Connectors ConnectorResolver

	Knowledge KnowledgeGrants

	// UserSkills lists the skills each user wrote; nil = none.
	UserSkills harness.UserSkills

	IndexBuilder *index.Builder

	Planner *injection.Planner

	Assembler *prompt.Assembler

	EmbeddingClient embeddings.EmbeddingClient

	// ToolSearchModel names the embedding model tool search ranks with; empty uses embeddings.ToolSearchModel.
	ToolSearchModel string

	// Reranker is the optional decision model that reorders the best candidates of each search, with how many it
	// sees and how long a search waits for it. Nil keeps the local ranking.
	Reranker         index.Reranker
	RerankCandidates int
	RerankTimeout    time.Duration

	// Cloud enables the cloud_workspace_bounds prompt section (daemon-wide).
	Cloud bool

	// AppFunctions returns the tools an app's own code provides (its
	// functions/ folder). Nil = none.
	AppFunctions func(appID, bundleDir string) []llm.ToolSpec

	// Visitor reports whether a user is someone who writes on the channel account of one of the app's users.
	Visitor func(userID string) bool

	cache sync.Map
	// latest finds an entry by app, agent and toolset alone: search and every tool call read the index that way.
	latest sync.Map // indexKey -> *cacheEntry

	builds atomic.Int64
}

// ArtifactBuilds counts how many times the tool index and its artifacts were built, one per cache entry.
func (b *Builder) ArtifactBuilds() int64 {
	if b == nil {
		return 0
	}
	return b.builds.Load()
}

func New(actions AvailableActions) *Builder {
	return &Builder{
		Actions:      actions,
		IndexBuilder: index.NewBuilder(),
		Planner:      &injection.Planner{},
		Assembler:    prompt.NewAssembler(),
	}
}

func (b *Builder) WithEmbeddings(client embeddings.EmbeddingClient) *Builder {
	b.EmbeddingClient = client
	return b
}

func (b *Builder) WithContributors(c PromptContributors) *Builder {
	b.Contributors = c
	return b
}

func (b *Builder) WithKnowledge(k KnowledgeGrants) *Builder {
	b.Knowledge = k
	return b
}

func (b *Builder) WithConnectors(c ConnectorResolver) *Builder {
	b.Connectors = c
	return b
}

// WithUserSkills makes the agents aware of the skills their user wrote.
func (b *Builder) WithUserSkills(s harness.UserSkills) *Builder {
	b.UserSkills = s
	return b
}

func (b *Builder) userSkills(in runtime.ContextRequest) []prompt.SkillEntry {
	if b.UserSkills == nil || !in.UseSkillEnabled || in.UserID == "" || in.App == nil || in.App.Meta == nil {
		return nil
	}
	list := b.UserSkills.UserSkills(in.App.Meta.AppID, in.UserID)
	out := make([]prompt.SkillEntry, 0, len(list))
	for _, sk := range list {
		out = append(out, prompt.SkillEntry{Name: strings.TrimPrefix(sk.Command, "/"), Description: sk.Description, Updated: sk.Updated})
	}
	return out
}

func (b *Builder) WithCloud(cloud bool) *Builder {
	b.Cloud = cloud
	return b
}

type cacheKey struct {
	AppID      string
	AppVersion string
	AgentID    string
	// The injected-primitive flags are part of the identity of a built context:
	// they decide whether ask_user / memory / agent_spawn / call_app / use_skill
	// are in the tool list. Without them in the key, a context built ONCE while a
	// flag was still false (e.g. a build that raced daemon start-up before the
	// AskUser bridge was wired) would be cached and served for the daemon's whole
	// life - the correct build could never replace it. Keying on the flags means
	// the true-flag build lives under its own key and always wins once wiring is
	// ready; the transient false-flag entry is simply never looked up again.
	Memory   bool
	History  bool
	Agent    bool
	CallApp  bool
	AskUser  bool
	UseSkill bool
	AgentMsg bool
	ReqConn  bool
	ReqSec   bool
	Report   bool
	// Toolset is the fingerprint of the tools this user may reach in the app (toolsetFingerprint). Users whose MCP
	// servers give them different tools get different entries, so one user's index, search results and execute_tool
	// targets never come from another user's toolset; users with the same tools share one entry.
	Toolset toolsetID
}

// EntryIdle is how long a built toolset stays in memory without a turn using it. Building one again takes
// milliseconds: its vectors are kept apart, per application.
var EntryIdle = time.Hour

type indexKey struct {
	app, agent string
	toolset    toolsetID
}

type cacheEntry struct {
	used      atomic.Int64                           // unix nanoseconds of the last turn
	in        atomic.Pointer[runtime.ContextRequest] // the app, the agent and the switches it was built for, no user
	once      sync.Once
	idx       *index.ToolIndex
	tools     []llm.ToolSpec
	focus     []injection.Candidate
	reachable []llm.ToolSpec
	mode      string
	sections  []domainmodule.PromptSection
	dynamic   map[string]string
	err       error
}

func (b *Builder) BuildFor(ctx context.Context, in runtime.ContextRequest) (runtime.ContextResult, error) {
	if b == nil {
		return runtime.ContextResult{}, nil
	}

	key := buildCacheKey(in)
	var universe []policy.AvailableAction
	if in.App != nil && in.App.Meta != nil {
		universe = b.universeFor(in.App.Meta.AppID, in.UserID)
	}
	key.Toolset = toolsetFingerprint(universe)
	entry := b.entryFor(ctx, key, in, universe)
	if entry.err != nil {
		return runtime.ContextResult{}, entry.err
	}
	sections := b.mergeConnectorSection(in, entry)
	tools := entry.tools
	tools, sections = b.mergeExtraModules(in, entry, tools, sections)
	tools, reachable, unknown := focusTools(in, entry, tools)
	turnSkills, unknownSkills := focusSkills(in)
	unknown = append(unknown, unknownSkills...)

	// Single source of connector tools: the Connector Hub, resolved live per
	// (user, app) and merged here — never in the per-app entry cache above. This
	// is the one place connector tools enter the toolset and the prompt, so they
	// stay per-user-correct and reflect a just-connected connector within a turn.
	if b.Connectors != nil && in.App != nil && in.App.Meta != nil && in.UserID != "" {
		conn := b.Connectors.ForUserApp(ctx, in.App.Meta.AppID, in.UserID)
		for _, extra := range in.ConnectorApps {
			if extra != "" && extra != in.App.Meta.AppID {
				conn = append(conn, b.Connectors.ForUserApp(ctx, extra, in.UserID)...)
			}
		}
		if len(conn) > 0 {
			tools = mergeConnectorSpecs(tools, conn)
			if sec := connectorSection(conn); sec != nil {
				sections = append(sections, *sec)
			}
		}
	}

	if b.Knowledge != nil && in.App != nil && in.App.Meta != nil {
		granted := in.UserID != "" && b.Knowledge.HasKnowledge(ctx, in.UserID, in.App.Meta.AppID)
		for _, extra := range in.ConnectorApps {
			if granted || in.UserID == "" {
				break
			}
			if extra != "" && extra != in.App.Meta.AppID {
				granted = b.Knowledge.HasKnowledge(ctx, in.UserID, extra)
			}
		}
		tools = withKnowledgeSearch(tools, granted)
	}

	tools = b.forVisitor(in, tools)

	return runtime.ContextResult{
		Tools:        tools,
		SystemPrompt: b.assemblePrompt(in, entry, sections, tools, turnSkills),
		Mode:         entry.mode,
		Reachable:    reachable,
		UnknownFocus: unknown,
	}, nil
}

// forVisitor leaves out the app's functions that it does not list for its visitors. The list of a turn is shared by all
// the users of the same tools, so it is copied, never changed.
func (b *Builder) forVisitor(in runtime.ContextRequest, tools []llm.ToolSpec) []llm.ToolSpec {
	if b.Visitor == nil || in.App == nil || in.App.Definition == nil || in.App.Definition.Tools == nil {
		return tools
	}
	caps := in.App.Definition.Tools.Capabilities
	if caps == nil || caps.Visitors == nil || !b.Visitor(in.UserID) {
		return tools
	}
	kept := make([]llm.ToolSpec, 0, len(tools))
	for _, t := range tools {
		if fn, ok := toolname.FunctionToolName(toolname.Canonicalize(t.Name)); ok && !caps.Visitors.RunsFunction(fn) {
			continue
		}
		kept = append(kept, t)
	}
	return kept
}

// entryFor is the built toolset of a key, built now when no turn has needed it yet.
func (b *Builder) entryFor(ctx context.Context, key cacheKey, in runtime.ContextRequest, universe []policy.AvailableAction) *cacheEntry {
	loaded, known := b.cache.LoadOrStore(key, &cacheEntry{})
	entry := loaded.(*cacheEntry)
	entry.used.Store(time.Now().UnixNano())
	if !known {
		b.dropIdle()
	}
	entry.once.Do(func() {
		b.builds.Add(1)
		entry.idx, entry.tools, entry.focus, entry.mode, entry.sections, entry.dynamic, entry.err = b.buildArtifacts(ctx, in, universe)
		entry.reachable = injection.SpecsOf(entry.focus)
		entry.in.Store(&runtime.ContextRequest{
			App: in.App, Agent: in.Agent,
			MemoryEnabled: in.MemoryEnabled, HistoryEnabled: in.HistoryEnabled, AgentEnabled: in.AgentEnabled,
			CallAppEnabled: in.CallAppEnabled, AskUserEnabled: in.AskUserEnabled, UseSkillEnabled: in.UseSkillEnabled,
			AgentMsgEnabled: in.AgentMsgEnabled, RequestConnectionEnabled: in.RequestConnectionEnabled,
			RequestSecretEnabled: in.RequestSecretEnabled, ReportProblemEnabled: in.ReportProblemEnabled,
		})
	})
	if !known && entry.err == nil && entry.idx != nil {
		b.latest.Store(indexKey{key.AppID, key.AgentID, key.Toolset}, entry)
	}
	return entry
}

func focusTools(in runtime.ContextRequest, e *cacheEntry, tools []llm.ToolSpec) (loaded, reachable []llm.ToolSpec, unknown []string) {
	if injection.Mode(e.mode) != injection.ModeFocused {
		return tools, nil, nil
	}
	core, budget := focusOf(in)
	req := in.Focus
	if kept := knownTools(e.focus, in.UsedTools); len(kept) > 0 {
		req.Preferred = append(slices.Clone(req.Preferred), kept...)
	}
	picked, unknown := injection.Focus(e.focus, core, req, budget)
	loaded = make([]llm.ToolSpec, 0, len(tools)+len(picked))
	loaded = append(append(loaded, tools...), picked...)
	return loaded, e.reachable, unknown
}

// knownTools keeps the names the user may still reach: a tool used earlier and since withdrawn from them, or removed
// from the app, is dropped without a word. The candidates are already past the agent's gates.
func knownTools(all []injection.Candidate, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	have := make(map[string]bool, len(all))
	for i := range all {
		for _, name := range []string{all[i].FQN, all[i].Spec.Name, all[i].Spec.Canonical} {
			have[name] = true
		}
	}
	var out []string
	for _, n := range names {
		if have[n] {
			out = append(out, n)
		}
	}
	return out
}

func focusOf(in runtime.ContextRequest) ([]string, int) {
	var core []string
	budget := 0
	if in.App != nil && in.App.Definition != nil && in.App.Definition.Runtime != nil && in.App.Definition.Runtime.ToolFocus != nil {
		core, budget = in.App.Definition.Runtime.ToolFocus.Core, in.App.Definition.Runtime.ToolFocus.Budget
	}
	if in.Agent != nil && in.Agent.ToolFocus != nil {
		core, budget = in.Agent.ToolFocus.Core, in.Agent.ToolFocus.Budget
	}
	if budget <= 0 {
		budget = injection.DefaultFocusBudget
	}
	return core, budget
}

func focusSkills(in runtime.ContextRequest) ([]prompt.CapabilityBody, []string) {
	if len(in.Focus.Skills) == 0 || in.App == nil || in.App.Definition == nil {
		return nil, nil
	}
	var catalog []schema.SkillEntry
	if dev := in.App.Definition.Dev; dev != nil {
		catalog = dev.Skills
	}
	var bodies []prompt.CapabilityBody
	var unknown []string
	seen := map[string]bool{}
	for _, raw := range in.Focus.Skills {
		name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "/"))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		body, err := rtskills.ResolveNamed(in.App.BundleDir, catalog, name)
		if err != nil || strings.TrimSpace(body) == "" {
			unknown = append(unknown, "skill:"+name)
			continue
		}
		bodies = append(bodies, prompt.CapabilityBody{Name: name, Body: body})
	}
	return bodies, unknown
}

func (b *Builder) assemblePrompt(in runtime.ContextRequest, e *cacheEntry, moduleSections []domainmodule.PromptSection, injected []llm.ToolSpec, turnSkills []prompt.CapabilityBody) string {
	asm := b.Assembler
	if asm == nil {
		asm = prompt.NewAssembler()
	}
	var siblings []schema.Agent
	var skills []prompt.SkillEntry
	own := b.userSkills(in)
	var caps []prompt.CapabilityBody
	if in.App != nil && in.App.Definition != nil {
		siblings = in.App.Definition.Agents
		var catalog []schema.SkillEntry
		if dev := in.App.Definition.Dev; dev != nil {
			catalog = dev.Skills
			for _, sk := range catalog {
				name := strings.TrimPrefix(sk.Command, "/")
				// A user's skill takes the place of the app's skill of the same name.
				if name == "" || slices.ContainsFunc(own, func(s prompt.SkillEntry) bool { return strings.EqualFold(s.Name, name) }) {
					continue
				}
				skills = append(skills, prompt.SkillEntry{
					Name:        name,
					Description: sk.Description,
				})
			}
		}
		if in.Agent != nil && len(in.Agent.Capabilities.Skills) > 0 {
			for _, raw := range in.Agent.Capabilities.Skills {
				name := strings.TrimSpace(strings.TrimPrefix(raw, "/"))
				if name == "" {
					continue
				}
				body, err := rtskills.ResolveNamed(in.App.BundleDir, catalog, name)
				if err != nil || strings.TrimSpace(body) == "" {
					continue
				}
				caps = append(caps, prompt.CapabilityBody{Name: name, Body: body})
			}
		}
	}
	for _, sk := range turnSkills {
		if !slices.ContainsFunc(caps, func(c prompt.CapabilityBody) bool { return c.Name == sk.Name }) {
			caps = append(caps, sk)
		}
	}
	return asm.Assemble(prompt.PromptContext{
		Skills:             skills,
		UserSkills:         own,
		CapabilityBodies:   caps,
		Agent:              in.Agent,
		AppName:            in.AppName,
		AppVersion:         in.AppVersion,
		InjectionMode:      injection.Mode(e.mode),
		ToolIndex:          e.idx,
		InjectedTools:      injected,
		MemoryEnabled:      in.MemoryEnabled,
		Memory:             in.Memory,
		Specialists:        specialistsFor(in.Agent, siblings),
		ModuleSections:     moduleSections,
		DynamicToolPrompts: e.dynamic,
		InjectIntent:       in.App != nil && in.App.InjectIntent(),
		Spoken:             in.App.Spoken(),
		Cloud:              b.Cloud,
	})
}

func (b *Builder) mergeConnectorSection(in runtime.ContextRequest, e *cacheEntry) []domainmodule.PromptSection {
	sections := make([]domainmodule.PromptSection, 0, len(e.sections)+1)
	for _, s := range e.sections {
		if isCachedConnectorTitle(s.Title) {
			continue
		}
		sections = append(sections, s)
	}
	return sections
}

func isCachedConnectorTitle(title string) bool {
	switch title {
	case "Associated connectors", "Available connectors (discovery)", "Connected connectors":
		return true
	default:
		return false
	}
}

// universeFor is every tool the user may reach in the app, before the agent's gates. Connector tools are left out
// when the Hub is their source: they are resolved live per turn and merged in BuildFor.
func (b *Builder) universeFor(appID, userID string) []policy.AvailableAction {
	if b.Actions == nil || appID == "" {
		return nil
	}
	universe := b.Actions.ForApp(appID, userID)
	if b.Connectors != nil && len(universe) > 0 {
		filtered := universe[:0:0]
		for _, a := range universe {
			if a.Module == connectorModuleID {
				continue
			}
			filtered = append(filtered, a)
		}
		universe = filtered
	}
	return universe
}

// toolsetID identifies a toolset inside this process.
type toolsetID [2]uint64

var toolsetSeeds = [2]maphash.Seed{maphash.MakeSeed(), maphash.MakeSeed()}

// toolsetFingerprint identifies a toolset by every tool's definition, whatever their order, so two users share a cache
// entry only when they may reach exactly the same tools. It runs on every turn and every tool call, so it allocates
// nothing: a tool whose lister computed a digest is read through it, the others through what the index keeps of them.
// The seeds are drawn at start-up and never leave the process: nobody can craft two toolsets that collide.
func toolsetFingerprint(universe []policy.AvailableAction) toolsetID {
	id := toolsetID{uint64(len(universe)), 0}
	for i := range toolsetSeeds {
		var h maphash.Hash
		h.SetSeed(toolsetSeeds[i])
		for k := range universe {
			a := &universe[k]
			h.Reset()
			h.WriteString(a.Module)
			h.WriteByte(0)
			h.WriteString(a.Action)
			h.WriteByte(0)
			if a.DiscoveryOnly {
				h.WriteByte(1)
			}
			if a.Spec != nil {
				h.WriteByte(2)
				if a.Spec.Digest != "" {
					h.WriteString(a.Spec.Digest)
				} else {
					h.WriteString(string(a.Spec.RiskLevel))
					h.WriteByte(0)
					h.WriteString(a.Spec.Description)
					for j := range a.Spec.Params {
						h.WriteByte(0)
						h.WriteString(a.Spec.Params[j].Name)
						h.WriteByte(0)
						h.WriteString(a.Spec.Params[j].Description)
					}
				}
			}
			id[i] += h.Sum64()
		}
	}
	return id
}

func (b *Builder) buildArtifacts(ctx context.Context, in runtime.ContextRequest, universe []policy.AvailableAction) (*index.ToolIndex, []llm.ToolSpec, []injection.Candidate, string, []domainmodule.PromptSection, map[string]string, error) {
	ib := b.IndexBuilder
	if ib == nil {
		ib = index.NewBuilder()
	}
	appActive := in.App != nil && in.App.Meta != nil && in.App.Meta.Enabled
	var caps *schema.CapabilitiesConfig
	if in.App != nil && in.App.Definition != nil && in.App.Definition.Tools != nil {
		caps = in.App.Definition.Tools.Capabilities
	}
	warnUnmatchedGuardTools(in.App, universe)
	idx := ib.Build(appActive, caps, in.Agent, universe)
	if idx != nil && b.Reranker != nil {
		idx.Reranker, idx.RerankCandidates, idx.RerankTimeout = b.Reranker, b.RerankCandidates, b.RerankTimeout
	}

	if b.EmbeddingClient != nil && idx != nil && len(idx.Tools) > 0 {
		model := b.ToolSearchModel
		if model == "" {
			model = embeddings.ToolSearchModel
		}
		// The vectors are computed in the background: the first turn never waits for the model, and searches rank
		// by keywords until the vectors are ready.
		scope := ""
		if in.App != nil && in.App.Meta != nil {
			scope = in.App.Meta.AppID
		}
		embeddings.AttachAsync(idx, b.EmbeddingClient, model, scope, slog.Default())
	}

	planner := b.Planner
	if planner == nil {
		planner = &injection.Planner{}
	}
	var rt *schema.RuntimeBlock
	if in.App != nil && in.App.Definition != nil {
		rt = in.App.Definition.Runtime
	}
	decision := planner.Plan(idx, in.Agent, rt)

	tools := decision.Tools
	directCount := len(tools)
	if in.MemoryEnabled {
		for _, s := range injection.MemoryToolSpecs() {
			if agentMayUse(in.Agent, canonicalName(s)) {
				tools = append(tools, s)
			}
		}
	}
	if in.HistoryEnabled {
		tools = append(tools, injection.HistoryToolSpecs()...)
	}
	if in.AgentEnabled {
		for _, s := range injection.AgentToolSpec() {
			if canonicalName(s) == "agent_spawn.agent" && (in.Agent == nil || in.Agent.Role != "coordinator") {
				continue
			}
			tools = append(tools, s)
		}
	}
	if in.CallAppEnabled {
		tools = append(tools, injection.CallAppSpec()...)
	}
	if in.AskUserEnabled {
		tools = append(tools, injection.AskUserSpec()...)
	}
	if in.RequestConnectionEnabled {
		tools = append(tools, injection.RequestConnectionSpec()...)
	}
	if in.RequestSecretEnabled {
		tools = append(tools, injection.RequestSecretSpec()...)
	}
	if in.ReportProblemEnabled {
		tools = append(tools, injection.ReportProblemSpec()...)
	}
	if in.App != nil && in.App.Definition != nil && in.App.Definition.UI != nil && len(in.App.Definition.UI.ClientTools) > 0 {
		tools = append(tools, injection.ClientToolSpecs(in.App.Definition.UI.ClientTools)...)
	}
	if b.AppFunctions != nil && in.App != nil && in.App.Meta != nil && in.App.BundleDir != "" {
		tools = append(tools, b.AppFunctions(in.App.Meta.AppID, in.App.BundleDir)...)
	}
	if in.UseSkillEnabled {
		tools = append(tools, injection.UseSkillSpec()...)
	}
	if in.AgentMsgEnabled {
		// ask_agent (+ check/list/cancel) are opt-in. reply is NOT injected here:
		// it's universal, added to every agent's builtins by the planner.
		tools = append(tools, injection.AskAgentSpec()...)
		reply := injection.ReplyToolSpec()
		if !hasToolNamed(tools, reply.Name) {
			tools = append(tools, reply)
		}
	}
	if idx != nil && len(tools) > directCount {
		ib.MergeExtra(idx, tools[directCount:])
	}

	if in.App.InjectIntent() {
		injection.AddIntentParam(tools)
		injection.AddIntentTo(decision.Candidates)
	}

	var moduleSections []domainmodule.PromptSection
	var dynamicToolPrompts map[string]string
	if b.Contributors != nil && idx != nil && len(idx.Categories) > 0 {
		authorized := make([]string, 0, len(idx.Categories))
		for m := range idx.Categories {
			authorized = append(authorized, m)
		}
		sort.Strings(authorized)
		scope := domainmodule.PromptScope{}
		if in.App != nil && in.App.Meta != nil {
			scope.AppID = in.App.Meta.AppID
		}
		if in.Agent != nil {
			scope.AgentID = in.Agent.ID
			scope.Role = in.Agent.Role
		}
		moduleSections, dynamicToolPrompts = b.Contributors.Gather(scope, authorized)
	}

	if decision.Mode == injection.ModeFocused && idx != nil {
		idx.Focused = true
	}
	return idx, tools, decision.Candidates, string(decision.Mode), moduleSections, dynamicToolPrompts, nil
}

func canonicalName(s llm.ToolSpec) string {
	if s.Canonical != "" {
		return s.Canonical
	}
	return toolname.Canonicalize(s.Name)
}

func agentMayUse(agent *schema.Agent, name string) bool {
	if agent == nil {
		return true
	}
	module, action, ok := strings.Cut(name, ".")
	if !ok {
		return true
	}
	return policy.AgentAllows(agent.Modules, module, action)
}

func buildCacheKey(in runtime.ContextRequest) cacheKey {
	k := cacheKey{}
	if in.App != nil && in.App.Meta != nil {
		k.AppID = in.App.Meta.AppID
	}
	if in.App != nil && in.App.Definition != nil {
		k.AppVersion = in.App.Definition.App.Version
	}
	if in.Agent != nil {
		k.AgentID = in.Agent.ID
	}
	k.Memory = in.MemoryEnabled
	k.History = in.HistoryEnabled
	k.Agent = in.AgentEnabled
	k.CallApp = in.CallAppEnabled
	k.AskUser = in.AskUserEnabled
	k.UseSkill = in.UseSkillEnabled
	k.AgentMsg = in.AgentMsgEnabled
	k.ReqConn = in.RequestConnectionEnabled
	k.ReqSec = in.RequestSecretEnabled
	k.Report = in.ReportProblemEnabled
	return k
}

// IndexFor is the tool index of this agent for this user: the one of the tools the user may reach now. A user's tools
// can change while a turn runs (an MCP server lists others, or stops answering), so a toolset no turn has started with
// is built here, once, from the user's own tools; otherwise the agent could search nothing until its next turn. It is
// nil for a user without tools, and for an agent no turn has run yet.
func (b *Builder) IndexFor(appID, agentID, userID string) *index.ToolIndex {
	if b == nil {
		return nil
	}
	universe := b.universeFor(appID, userID)
	toolset := toolsetFingerprint(universe)
	if e, ok := b.latest.Load(indexKey{appID, agentID, toolset}); ok {
		return e.(*cacheEntry).idx
	}
	var newest *cacheEntry
	var key cacheKey
	b.cache.Range(func(k, v any) bool {
		ck, entry := k.(cacheKey), v.(*cacheEntry)
		if ck.AppID != appID || ck.AgentID != agentID || entry.in.Load() == nil {
			return true
		}
		if newest == nil || entry.used.Load() > newest.used.Load() {
			newest, key = entry, ck
		}
		return true
	})
	if newest == nil || len(universe) == 0 {
		return nil
	}
	key.Toolset = toolset
	return b.entryFor(context.Background(), key, *newest.in.Load(), universe).idx
}

// dropIdle frees the toolsets no turn used for EntryIdle. It runs when a new one is built, the only time the cache
// grows; without it every change of a user's tools would stay in memory until the process stops.
func (b *Builder) dropIdle() {
	before := time.Now().Add(-EntryIdle).UnixNano()
	b.cache.Range(func(k, v any) bool {
		if used := v.(*cacheEntry).used.Load(); used != 0 && used < before {
			b.drop(k.(cacheKey), v)
		}
		return true
	})
}

// drop forgets one entry, and the direct way to it when it leads there.
func (b *Builder) drop(k cacheKey, entry any) {
	b.cache.CompareAndDelete(k, entry)
	b.latest.CompareAndDelete(indexKey{k.AppID, k.AgentID, k.Toolset}, entry)
}

func (b *Builder) Invalidate(appID, appVersion, agentID string) {
	if b == nil {
		return
	}
	b.cache.Range(func(k, v any) bool {
		ck := k.(cacheKey)
		if appID != "" && ck.AppID != appID {
			return true
		}
		if appVersion != "" && ck.AppVersion != appVersion {
			return true
		}
		if agentID != "" && ck.AgentID != agentID {
			return true
		}
		b.drop(ck, v)
		return true
	})
}

func specialistsFor(agent *schema.Agent, siblings []schema.Agent) []prompt.SpecialistEntry {
	if agent == nil || agent.Role != "coordinator" || len(agent.DelegateTo) == 0 {
		return nil
	}
	specialty := make(map[string]string, len(siblings))
	for i := range siblings {
		specialty[siblings[i].ID] = siblings[i].Specialty
	}
	out := make([]prompt.SpecialistEntry, 0, len(agent.DelegateTo))
	for _, d := range agent.DelegateTo {
		out = append(out, prompt.SpecialistEntry{
			ID:           d.ID,
			Specialty:    specialty[d.ID],
			Instructions: d.Instructions,
		})
	}
	return out
}

func (b *Builder) CacheDebug() []string {
	if b == nil {
		return nil
	}
	var out []string
	b.cache.Range(func(k, v any) bool {
		ck := k.(cacheKey)
		e := v.(*cacheEntry)
		state := "idx"
		if e.idx == nil {
			state = "idx=nil"
		}
		if e.err != nil {
			state += " err=" + e.err.Error()
		}
		out = append(out, fmt.Sprintf("app=%q ver=%q agent=%q %s", ck.AppID, ck.AppVersion, ck.AgentID, state))
		return true
	})
	return out
}

func (b *Builder) mergeExtraModules(in runtime.ContextRequest, e *cacheEntry, tools []llm.ToolSpec, sections []domainmodule.PromptSection) ([]llm.ToolSpec, []domainmodule.PromptSection) {
	if len(in.ExtraModules) == 0 {
		return tools, sections
	}
	src, ok := b.Actions.(ModuleActions)
	if !ok {
		return tools, sections
	}
	var missing []string
	for _, m := range in.ExtraModules {
		if m != "" && !offersModule(tools, m) {
			missing = append(missing, m)
		}
	}
	if len(missing) > 0 {
		tools = mergeModuleSpecs(tools, src.ForModules(missing))
		if b.Contributors != nil {
			scope := domainmodule.PromptScope{}
			if in.App != nil && in.App.Meta != nil {
				scope.AppID = in.App.Meta.AppID
			}
			if in.Agent != nil {
				scope.AgentID = in.Agent.ID
				scope.Role = in.Agent.Role
			}
			extra, _ := b.Contributors.Gather(scope, missing)
			sections = append(sections, extra...)
		}
	}
	for _, m := range in.ExtraModules {
		if m == "tasks" {
			tools = withoutSessionTodo(tools)
		}
	}
	return tools, sections
}

func offersModule(tools []llm.ToolSpec, module string) bool {
	for _, t := range tools {
		n := strings.Replace(t.Name, "__", ".", 1)
		if strings.HasPrefix(n, module+".") {
			return true
		}
	}
	return false
}

func mergeModuleSpecs(base []llm.ToolSpec, actions []policy.AvailableAction) []llm.ToolSpec {
	if len(actions) == 0 {
		return base
	}
	out := make([]llm.ToolSpec, len(base), len(base)+len(actions))
	copy(out, base)
	seen := make(map[string]struct{}, len(out))
	for _, t := range out {
		seen[t.Name] = struct{}{}
	}
	for _, a := range actions {
		if a.Spec == nil || a.Module == "" || a.Action == "" {
			continue
		}
		wire := a.Module + "__" + a.Action
		if _, dup := seen[wire]; dup {
			continue
		}
		seen[wire] = struct{}{}
		params, _ := a.Spec.ToJSONSchema()["parameters"].(map[string]any)
		out = append(out, llm.ToolSpec{Name: wire, Description: a.Spec.Description, Parameters: params})
	}
	return out
}

func withoutSessionTodo(tools []llm.ToolSpec) []llm.ToolSpec {
	out := make([]llm.ToolSpec, 0, len(tools))
	for _, t := range tools {
		switch strings.Replace(t.Name, "__", ".", 1) {
		case "memory.task_create", "memory.task_update",
			"context_builder.ask_agent", "context_builder.check_agent",
			"context_builder.cancel_agent", "context_builder.list_agent_sessions":
			continue
		}
		out = append(out, t)
	}
	return out
}

func withKnowledgeSearch(tools []llm.ToolSpec, granted bool) []llm.ToolSpec {
	search := injection.KnowledgeSearchTool()
	out := make([]llm.ToolSpec, 0, len(tools)+1)
	found := false
	for _, t := range tools {
		if t.Name == search.Name {
			if !granted {
				continue
			}
			found = true
		}
		out = append(out, t)
	}
	if granted && !found {
		out = append(out, search)
	}
	return out
}

func hasToolNamed(tools []llm.ToolSpec, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}
