// Package hostwire assembles the default harness from what the host offers.
package hostwire

import (
	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness"
	"github.com/tidert/tidert/runtime/pkg/harness/bgtask"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/subagent"
)

var _ harness.Factory = Build

// Build is the default harness factory.
func Build(h harness.Host) (harness.Harness, error) {
	rc := h.Config.Runtime
	eng, err := runtime.New(h.Apps, h.Sessions, h.LLM, h.Logger)
	if err != nil {
		return harness.Harness{}, err
	}
	eng.Pool = turn.NewPool(turn.PoolConfig{
		GlobalCap:  rc.MaxConcurrentTurnsGlobal,
		PerAppCap:  rc.MaxConcurrentTurnsPerApp,
		PerUserCap: rc.MaxConcurrentTurnsPerUser,
		AppCap:     h.AppConcurrencyCap,
	})

	eng.Streaming = rc.Streaming
	eng.ContextTouch = h.ContextTouch
	eng.ContextSettle = h.ContextSettle
	eng.DrainMidTurnInject = h.DrainMidTurnInject
	eng.ApprovalSummary = h.ApprovalSummary
	eng.ContextRecordParts = h.ContextRecordParts
	eng.ContextLookup = h.ContextLookup
	eng.ConnectorScopes = h.ConnectorScopes
	eng.TaskContext = h.TaskContext
	eng.SessionModules = h.SessionModules
	eng.SessionToolGuard = h.SessionToolGuard
	eng.IdentityGuard = h.IdentityGuard
	eng.ChannelBriefing = h.ChannelBriefing
	eng.IdentityVars = h.IdentityVars
	eng.AccountProfile = h.AccountProfile
	eng.LocalizeNames = h.LocalizeNames
	eng.LanguageNote = h.LanguageNote
	eng.UserTimezone = h.UserTimezone
	eng.ModelWindowLookup = h.ModelWindow
	eng.ModelWindowWarm = h.ModelWindowWarm
	eng.ToolTimeout = rc.ToolTimeout
	eng.ResponseNormalizer = llm.NormalizeTextToolCalls
	eng.ApprovalRegistry = h.ApprovalRegistry
	eng.PolicyEvaluator = &runtime.DefaultPolicyEvaluator{
		Lookup: h.ToolSpecs,
		// Per-user connector authorization: the gate resolves through the exact
		// same effectiveAllowed the tool catalog uses, so what the agent can CALL
		// always matches what it can SEE.
		SessionModules: eng.SessionModules,
		Visitor:        h.Visitor,
	}
	if h.Config != nil {
		d := h.Config.Guard.Decision
		eng.Guard = newGuard(decisionModel{Use: "guard", URL: d.URL, Model: d.Model, Env: d.APIKeyEnv, UserToken: d.UserToken, AppNamespace: h.Config.Workers.LLM.AppNamespace}, d.Timeout)
	}
	eng.PathPolicies = h.PathPolicies
	eng.MiddlewareCustomFactory = h.Middleware

	contextBuilder := wiring.New(h.Actions)
	if h.Embeddings != nil {
		contextBuilder = contextBuilder.WithEmbeddings(h.Embeddings)
		contextBuilder.ToolSearchModel = h.ToolSearchModel
	}
	if h.Config != nil {
		d := h.Config.ToolSearch.Decision
		if rr, ok := decisionReranker(d.Enabled, decisionModel{Use: "tool search", URL: d.URL, Model: d.Model, Env: d.APIKeyEnv, UserToken: d.UserToken, AppNamespace: h.Config.Workers.LLM.AppNamespace}); ok {
			contextBuilder.Reranker = rr
			contextBuilder.RerankCandidates = h.Config.ToolSearch.Decision.Candidates
			contextBuilder.RerankTimeout = h.Config.ToolSearch.Decision.Timeout
		}
	}
	contextBuilder = contextBuilder.WithCloud(h.Config.Server.Cloud)
	contextBuilder = contextBuilder.WithKnowledge(h.Knowledge)
	contextBuilder = contextBuilder.WithContributors(h.Contributors)
	if h.UserSkills != nil {
		contextBuilder = contextBuilder.WithUserSkills(h.UserSkills)
	}
	// Single runtime source of connector tools: the Connector Hub, resolved live
	// per (user, app). When wired, the context builder merges connector tools and
	// emits the connectors prompt section from it.
	if h.Connectors != nil {
		contextBuilder = contextBuilder.WithConnectors(h.Connectors)
	}
	contextBuilder.AppFunctions = h.AppFunctions
	contextBuilder.Visitor = h.Visitor
	eng.Context = contextBuilder

	eng.Blobs = h.Blobs
	if h.Credentials != nil {
		eng.CredResolver = h.Credentials
	}
	eng.AppSecrets = h.AppSecrets
	if h.MediaGen != nil {
		eng.MediaGen = h.MediaGen
	}
	eng.BackgroundNotifications = h.Notifications

	agentMgr := subagent.New(h.Logger)
	agentMgr.AttachRunner(eng)
	agentMgr.AttachSink(h.Sessions)
	agentKV := subagent.NewKV()
	agentMgr.MaxDepth = rc.MaxAgentDepth
	agentMgr.MaxAgentsPerRoot = rc.MaxAgentsPerSession
	agentMgr.Settings = subAgentSettings(h.Apps)
	eng.MaxCallAppDepth = rc.MaxCallAppDepth
	if n := rc.MaxConcurrentLLMCalls; n > 0 {
		eng.LLMSem = runtime.NewPrioritySemaphore(n)
	}

	eng.SkillLoader = skillContentAdapter{inner: h.SkillLoader}

	eng.Dispatcher = &meta.MetaDispatcher{
		LocalizeNames: eng.LocalizeNames,
		IndexLookup: func(appID, agentID, userID string) *index.ToolIndex {
			return contextBuilder.IndexFor(appID, agentID, userID)
		},
		Inner:                 h.Tools,
		Replay:                h.Replay,
		Background:            h.Background,
		SkillLoader:           h.SkillLoader,
		Agents:                agentManagerAdapter{m: agentMgr},
		KV:                    agentKV,
		CoordinatorLookup:     newCoordinatorLookup(h.Apps),
		DelegateAllowedLookup: newDelegateAllowedLookup(h.Apps),
		Memory:                eng,
		Progress:              h.Progress,
		Gate:                  eng,
		Logger:                h.Logger,
		AskUser:               h.AskUser,
		ClientTools:           h.ClientTools,
		Functions:             h.Functions,
		ModeSwitch:            h.ModeSwitch,
		SessionEvents:         h.SessionEvents,
		AgentMessenger:        h.AgentMessenger,
		WebBaseURL:            h.Config.Server.WebBaseURL,
		KnowledgeSearch:       h.KnowledgeSearch,
		KnowledgeScopes:       h.ConnectorScopes,
		IdentityResolver:      h.IdentityResolver,
	}

	if h.PrepareSummary != nil {
		eng.PrepareSummary = h.PrepareSummary
		eng.MicroCompactView = h.MicroCompactView
	}
	eng.Compactor = h.Compactor
	if h.PromptCounter != nil {
		eng.PromptCounter = h.PromptCounter
	}
	eng.MessageFramePrior = h.MessageFramePrior
	eng.SessionCacheSize = h.SessionCacheSize
	if hr := h.History; hr != nil && hr.Transcript != nil {
		eng.HistoryRecall = true
		if md, ok := eng.Dispatcher.(*meta.MetaDispatcher); ok {
			md.History = &meta.HistoryRecall{Reader: transcriptFunc(hr.Transcript), MaxHits: hr.MaxHits, SnippetSize: hr.SnippetSize, ReadChars: hr.ReadChars}
		}
	}
	if rc := h.Recall; rc != nil && rc.Search != nil {
		search := rc.Search
		eng.Recall = func(sessionID, query string, k int) ([]runtime.RecallHit, bool) {
			hits, ready := search(sessionID, query, k)
			out := make([]runtime.RecallHit, len(hits))
			for i, x := range hits {
				out[i] = runtime.RecallHit{Session: x.Session, Seq: x.Seq, Part: x.Part, Time: x.Time, Role: x.Role, Text: x.Text, Score: x.Score}
			}
			return out, ready
		}
		eng.RecallMaxHits, eng.RecallShare, eng.RecallMaxBytes = rc.MaxHits, rc.Share, rc.MaxBytes
		eng.RecallOnTools, eng.RecallToolMaxBytes, eng.RecallQueryBytes = rc.OnTools, rc.ToolMax, rc.QueryMax
		if md, ok := eng.Dispatcher.(*meta.MetaDispatcher); ok && md.History != nil {
			md.History.Search = func(sessionID, query string, k int) ([]meta.HistoryHit, bool) {
				hits, ready := search(sessionID, query, k)
				out := make([]meta.HistoryHit, len(hits))
				for i, x := range hits {
					out[i] = meta.HistoryHit{Seq: x.Seq, Time: x.Time, Role: x.Role, Text: x.Text}
				}
				return out, ready
			}
		}
	}
	if h.Hooks != nil {
		eng.Hooks = h.Hooks(runtime.HookDispatcher{Engine: eng, Next: eng.Dispatcher})
	}

	if bg, ok := h.Background.(*bgtask.Manager); ok && bg != nil {
		eng.Dispatcher = bgtask.NewPromotingDispatcher(eng.Dispatcher, bg, bgtask.DefaultPromoteThreshold)
	}

	return harness.Harness{
		Runner:    eng,
		OneShot:   eng,
		Lifecycle: eng,
		GrantOnce: eng.GrantOnce,
		Agents:    agentMgr,
		Prompts:   contextBuilder,
	}, nil
}

type transcriptFunc func(sessionID string) ([]sessionstore.Message, error)

func (f transcriptFunc) Transcript(sessionID string) ([]sessionstore.Message, error) {
	return f(sessionID)
}
