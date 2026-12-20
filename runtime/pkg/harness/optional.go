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

// ContextMeasurer measures the request a session's next model call would send, the way that call will measure it. It
// is the one measure of a session's context: the gauge and every compaction read it. ok is false when the harness has
// not prepared a request for this session and this model since it started.
type ContextMeasurer interface {
	MeasureContext(sessionID, model string) (ContextMeasure, bool)
}

// ContextMeasure is a request's size in tokens, and its parts. Exact is false when some text could only be counted by
// the model's provider and is not counted yet.
type ContextMeasure struct {
	Total    int
	System   int
	Tools    int
	Messages int
	Exact    bool
	// Parts is what the request is made of, piece by piece, counted the way the request is.
	Parts ContextParts
}

// ContextParts splits a request into what it is made of. Every figure is a count of the text the model receives, by
// the model's own tokenizer or its provider; Framing is the rest of the measure, what the provider adds around the
// messages, and FramingMeasured says whether it comes from the provider's count of the last request or from what was
// learned before it. LastUser is part of User. Total is the sum of the parts: the measure's Total, unless the provider
// counted fewer tokens than the pieces hold, when Framing is 0 and not measured.
type ContextParts struct {
	Total           int
	Instructions    int
	Tools           int
	ToolList        []ToolTokens
	Summary         int
	Recalls         int
	User            int
	LastUser        int
	Assistant       int
	ToolCalls       int
	ToolResults     int
	Media           int
	Framing         int
	FramingMeasured bool
	Exact           bool
}

// ToolTokens is what one tool's definition weighs in the request.
type ToolTokens struct {
	Name   string
	Tokens int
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
