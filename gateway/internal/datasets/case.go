// Package datasets keeps sets of past conversations frozen as test cases, so
// a new runtime version, model, prompt or agent framework can be replayed on
// the same work and compared with what happened.
package datasets

import "time"

// CaseFormat names the framework-neutral view of a conversation.
const CaseFormat = "tide.case.v1"

// Case is a conversation as a list of turns: what the user wrote, the tools
// the agent called with their arguments and results, and what it answered.
// It is built from the model calls the gateway kept, so any agent framework
// whose calls go through the gateway can be recorded.
type Case struct {
	Format string `json:"format"`
	Source Source `json:"source"`
	Turns  []Turn `json:"turns"`
}

// Source says where a case comes from and how faithful it is.
type Source struct {
	Kind       string    `json:"kind"`
	SessionID  string    `json:"session_id"`
	AppID      string    `json:"app_id,omitempty"`
	UserID     string    `json:"user_id,omitempty"`
	Models     []string  `json:"models,omitempty"`
	CapturedAt time.Time `json:"captured_at"`
	Complete   bool      `json:"complete"`
	Gaps       []string  `json:"gaps,omitempty"`
}

// Turn is one user message and everything the agent did for it.
type Turn struct {
	TraceID    string  `json:"trace_id,omitempty"`
	At         string  `json:"at"`
	User       string  `json:"user"`
	Steps      []Step  `json:"steps,omitempty"`
	Answer     string  `json:"answer"`
	Model      string  `json:"model,omitempty"`
	ModelCalls int     `json:"model_calls"`
	CostUSD    float64 `json:"cost_usd"`
	DurationMs int64   `json:"duration_ms"`
}

// Step is one tool call of a turn.
type Step struct {
	Tool   string `json:"tool"`
	CallID string `json:"call_id,omitempty"`
	Args   string `json:"args"`
	Result string `json:"result"`
	Error  bool   `json:"error,omitempty"`
	Missed bool   `json:"missed,omitempty"`
}

// ToolCalls counts the tool calls of every turn.
func (c Case) ToolCalls() int {
	n := 0
	for _, t := range c.Turns {
		n += len(t.Steps)
	}
	return n
}
