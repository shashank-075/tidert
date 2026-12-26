package harness

//go:generate go run facades_gen.go

import (
	"context"
	"log/slog"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/embeddings"
	"github.com/tidert/tidert/runtime/internal/application/hooks"
	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/domain/ports"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/platform/config"
)

// Factory builds a harness from what the host offers. The composition root picks it;
// the host never knows which harness it runs.
type Factory func(Host) (Harness, error)

// Host is what the daemon hands a harness at startup. Nil fields are features the host
// does not offer.
type Host struct {
	Config   *config.Config
	Logger   *slog.Logger
	Apps     appmgr.Manager
	Sessions *sessionstore.Bus
	LLM      *llm.Client

	// Tools: the core tool bus, approval and policy.
	Tools            ToolDispatcher
	Background       BackgroundManager
	ApprovalRegistry *approval.Registry
	ApprovalSummary  func(userID, toolName string, params map[string]any) string
	ToolSpecs        ToolSpecLookup
	PathPolicies     PathPolicySource
	Middleware       func(name string, cfg map[string]any) (ports.AppMiddleware, error)
	Notifications    BackgroundNotifier

	// Context the prompt is built from.
	Actions      AvailableActions
	Contributors PromptContributors
	Knowledge    KnowledgeGrants
	Connectors   ConnectorResolver
	Embeddings   embeddings.EmbeddingClient
	// ToolSearchModel names the embedding model tool search ranks with; empty uses embeddings.ToolSearchModel.
	ToolSearchModel string
	AppFunctions    func(appID, bundleDir string) []llm.ToolSpec

	// Session and user facts.
	ContextTouch       func(sessionID string)
	ContextSettle      func(sessionID string)
	ContextRecordParts func(sessionID string, system []string, tools []llm.ToolSpec)
	ContextLookup      func(sessionID string) (contextsvc.ContextView, bool)
	DrainMidTurnInject func(ctx context.Context, sessionID, appID string) bool
	ConnectorScopes    func(sessionID string) []string
	TaskContext        func(sessionID string) map[string]any
	SessionModules     func(sessionID string) []string
	SessionToolGuard   func(sessionID, toolName string) string
	IdentityGuard      func(sessionID, module, action string, args map[string]any) (verdict, reason string)
	ChannelBriefing    func(sessionID string) (string, bool)
	IdentityVars       func(sessionID string) (company, agent map[string]any)
	AccountProfile     func(userID string) map[string]any
	Visitor            func(userID string) bool
	LocalizeNames      func(sessionID, text string) string
	LanguageNote       func(sessionID string) string
	UserTimezone       func(userID string) string
	ModelWindow        func(model string) int
	ModelWindowWarm    func(userJWT, model string)
	AppConcurrencyCap  func(appID string) int

	// Services.
	Blobs             BlobLoader
	Credentials       CredentialResolver
	AppSecrets        AppSecretLookup
	MediaGen          MediaGenerator
	Compactor         EmergencyCompactor
	PromptCounter     PromptCounter
	MessageFramePrior int
	// PrepareSummary is set when summaries are kept ahead of time; MicroCompactView goes with it.
	PrepareSummary   func(sessionID, jwt string)
	MicroCompactView bool
	History          *HistoryRecall
	Recall           *Recall
	SessionCacheSize int
	// Hooks builds the app hook source; it calls tools through the harness dispatcher.
	Hooks func(caller ToolDispatcher) HookSource

	// Bridges for the agent-facing meta tools.
	AskUser          AskUserBridge
	ClientTools      ClientToolBridge
	Functions        FunctionBridge
	ModeSwitch       ModeSwitcher
	SessionEvents    EventWaiter
	AgentMessenger   AgentMessenger
	KnowledgeSearch  KnowledgeSearcher
	IdentityResolver func(ctx context.Context, userID, handle string) (appID, agentID string, err error)
	SkillLoader      SkillLoader
	UserSkills       UserSkills
	Progress         func(ctx context.Context, ev sessionstore.Event)
	Replay           ToolReplayer
}

// Harness is what a harness hands back. Runner is the only required capability; the host
// discovers the optional ones (ToolExecutor, VoiceContextProvider…) with a type assertion
// on Runner.
type Harness struct {
	Runner    Runner
	OneShot   OneShotInvoker
	Lifecycle LifecycleFirer
	GrantOnce func(sessionID, toolName string, params map[string]any)
	Agents    SubAgents
	Prompts   PromptCache
}

type LifecycleFirer interface {
	FireLifecycle(ctx context.Context, event schema.HookEvent, appID, sessionID, userID string) hooks.FireResult
}

type SubAgents interface {
	Start(ctx context.Context)
	Stop()
	List(root string) []RunSnapshot
	CancelWithReason(root, runID, reason string) (int, error)
	CancelAll(root string) int
}

type PromptCache interface {
	Invalidate(appID, appVersion, agentID string)
}

// ToolReplayer answers the tool calls of a replayed conversation from what the
// original conversation recorded, so a replay never acts on real data. ok is
// false for a conversation that is not a replay.
type ToolReplayer interface {
	// Active is checked first on every tool call: it must cost no more than
	// an atomic read while no replay runs.
	Active(sessionID string) bool
	Replay(sessionID, tool string, args map[string]any) (out ToolOutcome, ok bool)
}

// LiveToolReplayer is a ToolReplayer that can also run a replay's tools for
// real: then each call runs and its outcome is compared with the original's.
type LiveToolReplayer interface {
	ToolReplayer
	Live(sessionID string) bool
	Observe(sessionID, tool string, args map[string]any, out ToolOutcome)
}
