package harness

import (
	"context"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

// Optional capabilities of a harness. The host checks for them with a type assertion on
// the Runner and degrades when a harness does not offer one.

type ToolExecutor interface {
	ExecuteToolGated(ctx context.Context, inv ToolInvocation) ToolOutcome
}

// TurnRecoverer closes a turn a restart cut short, the way the next turn
// would, so what happens next is recorded after it.
type TurnRecoverer interface {
	RecoverInterruptedTurn(ctx context.Context, sessionID string) error
}

type VoiceContextProvider interface {
	VoiceContextFor(ctx context.Context, appID, agentID, userID, sessionID string) (systemPrompt string, tools []llm.ToolSpec, err error)
}

type SessionPrewarmer interface {
	PreWarmSession(sessionID, appID string)
}

type BusinessVarExpander interface {
	ExpandBusinessVars(sessionID, text string) string
}

type ToolSurfaceDebugger interface {
	VoiceContextProvider
	ToolIndexFQNs(ctx context.Context, appID, agentID, userID string) []string
	ContextCacheDebug() []string
}

// RealtimeToolHost is what realtime voice needs: the agent's context and a gated tool call.
type RealtimeToolHost interface {
	VoiceContextProvider
	ToolExecutor
}
