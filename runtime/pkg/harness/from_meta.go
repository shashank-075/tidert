package harness

import (
	"context"
	"sort"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

type AgentManager interface {
	Spawn(ctx context.Context, req AgentSpawnRequest) (runID string, err error)
	SpawnBatch(ctx context.Context, reqs []AgentSpawnRequest) ([]string, error)
	Wait(ctx context.Context, rootSession, runID string, timeoutSecs float64) (AgentSnapshot, error)
	WaitAll(ctx context.Context, rootSession string, runIDs []string, timeoutSecs float64) ([]AgentSnapshot, error)
	Status(rootSession, runID string) (AgentSnapshot, error)
	List(rootSession string) []AgentSnapshot
	Cancel(rootSession, runID string) error
	CancelTree(rootSession, runID string) int
}

type AgentSpawnRequest struct {
	AppID        string
	RootSession  string
	UserID       string
	UserJWT      string
	AgentID      string
	Task         string
	MemorySeed   string
	ParentRunID  string
	ParentCallID string

	ClientContext map[string]any
	TraceParent   string

	InheritContext bool
}

type AgentSnapshot struct {
	RunID       string `json:"run_id"`
	AgentID     string `json:"agent_id"`
	ParentRunID string `json:"parent_run_id,omitempty"`
	Status      string `json:"status"`
	Depth       int    `json:"depth"`
	DurationMs  int64  `json:"duration_ms"`
	ToolCalls   int64  `json:"tool_calls"`
	LLMCalls    int64  `json:"llm_calls"`
	TokensIn    int64  `json:"tokens_in"`
	TokensOut   int64  `json:"tokens_out"`
	Children    int64  `json:"children"`
	Content     string `json:"content,omitempty"`
	Error       string `json:"error,omitempty"`
}

// AgentMessenger is the inter-agent messaging backend (implemented server-side).
// Ask delivers a question from the caller agent into a target agent's session
// (same workspace) and returns a message_id the target answers with reply;
// Reply routes an answer back to the asker, correlated by message_id. The
// implementation enforces workspace isolation — these calls can never cross a
// workspace boundary. Nil means the feature is unavailable for this daemon.
type AgentMessenger interface {
	Ask(ctx context.Context, callerUser, callerApp, callerAgent, callerSession, callerJWT, targetApp, targetAgent, targetSession, question string, hops int, newSession bool) (messageID, status, sessionID string, err error)
	Reply(ctx context.Context, replierUser, replierApp, replierAgent, inReplyTo, answer string) (status string, err error)
	Check(ctx context.Context, callerUser, messageID string) (status, targetSession string, err error)
	ListSessions(ctx context.Context, callerUser, callerSession, targetApp string) ([]AgentSessionInfo, error)
	Cancel(ctx context.Context, callerUser, messageID string) (status string, err error)
	ListAgents(ctx context.Context, callerUser, callerApp string) ([]AgentDirectoryEntry, error)
	AttachFile(ctx context.Context, callerUser, callerApp, callerSession, targetApp, targetSession, path, name string) (FileRef, error)
}

// FileRef is a durable, downloadable reference to a file in a session's workdir,
// self-contained (app + session + path) so it renders as a download anywhere —
// the same chat, another agent's relay, or a channel — always workspace-isolated
// and workdir-scoped by the server that serves it.
type FileRef struct {
	AppID     string `json:"app_id"`
	SessionID string `json:"session_id"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Size      int64  `json:"size,omitempty"`
	Mime      string `json:"mime,omitempty"`
}

// AgentSessionInfo is a compact view of one session of a target app, so an
// asking agent can pick which session to address.
type AgentSessionInfo struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title,omitempty"`
	Running   bool   `json:"running"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// AgentDirectoryEntry is one addressable agent (app) in the workspace roster.
type AgentDirectoryEntry struct {
	AppID       string `json:"app_id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ClientToolRequest is one call of an app's ui.client_tools entry.
type ClientToolRequest struct {
	SessionID string
	AppID     string
	UserID    string
	Name      string
	Args      map[string]any
}

// ClientToolResult: Shown for a display tool (nothing to wait for); otherwise
// Output is what the app returned, or Failed with the reason.
type ClientToolResult struct {
	Shown  bool
	Output string
	Failed bool
}

type ClientToolBridge interface {
	RunClientTool(ctx context.Context, req ClientToolRequest) (ClientToolResult, error)
}

// FunctionRequest is one call of a function of the app (functions/<name>.ts).
type FunctionRequest struct {
	SessionID string
	AppID     string
	UserID    string
	Name      string
	Args      map[string]any
}

// FunctionResult: Output (any JSON value) or Failed with the reason.
type FunctionResult struct {
	Output any
	Failed bool
	Reason string
}

type FunctionBridge interface {
	RunFunction(ctx context.Context, req FunctionRequest) (FunctionResult, error)
}

// KnowledgeHit is one retrieved passage returned to the agent.
type KnowledgeHit struct {
	Text   string  `json:"text"`
	Source string  `json:"source"`
	Score  float32 `json:"score"`
}

// KnowledgeSearcher resolves and searches the knowledge bases GRANTED to this
// (userID, appID) — resolved server-side from the authenticated caller, never
// from the agent's arguments. This is the multi-tenant guarantee: an agent can
// only ever reach knowledge in a workspace the caller belongs to.
type KnowledgeSearcher func(ctx context.Context, userID, appID, query string, topK int) ([]KnowledgeHit, error)

func FairMerge(groups [][]KnowledgeHit, topK int) []KnowledgeHit {
	if topK <= 0 {
		return nil
	}
	for _, g := range groups {
		sort.SliceStable(g, func(i, j int) bool { return g[i].Score > g[j].Score })
	}
	var bests []KnowledgeHit
	for _, g := range groups {
		if len(g) > 0 {
			bests = append(bests, g[0])
		}
	}
	sort.SliceStable(bests, func(i, j int) bool { return bests[i].Score > bests[j].Score })
	if len(bests) > topK {
		bests = bests[:topK]
	}
	type key struct{ text, source string }
	seen := map[key]bool{}
	out := make([]KnowledgeHit, 0, topK)
	for _, h := range bests {
		k := key{h.Text, h.Source}
		if !seen[k] {
			seen[k] = true
			out = append(out, h)
		}
	}
	var rest []KnowledgeHit
	for _, g := range groups {
		for i := 1; i < len(g); i++ {
			rest = append(rest, g[i])
		}
	}
	sort.SliceStable(rest, func(i, j int) bool { return rest[i].Score > rest[j].Score })
	for _, h := range rest {
		if len(out) >= topK {
			break
		}
		k := key{h.Text, h.Source}
		if !seen[k] {
			seen[k] = true
			out = append(out, h)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

// ModeSwitcher performs an agent-initiated mode change. It is injected by the
// daemon (the engine has the app's declared modes and owns the session), so
// this package stays free of that wiring. Nil unless the app opts in with
// runtime.agent_can_switch_mode - and the change_mode tool is only ever offered
// in that case, so a nil here is a wiring error, not a normal state.
//
// The implementation validates the target mode, runs whatever confirmation the
// switch requires (a user can cancel it), and applies the change. It returns the
// mode that is active afterwards, or an error whose text is surfaced verbatim to
// the agent (an unknown mode, or the user having cancelled the switch).
type ModeSwitcher interface {
	SwitchMode(ctx context.Context, call ToolInvocation, targetMode, reason string) (SwitchedMode, error)
}

// SwitchedMode describes the mode the agent just entered, so the change_mode
// result can hand the agent its new operating instructions immediately - not
// wait for the next turn's context to catch up.
type SwitchedMode struct {
	ID           string
	Label        string
	Description  string
	Instructions string // the mode's own system_prompt, if any
}

type AskUserBridge interface {
	Ask(ctx context.Context, req AskUserRequest) (string, error)
}

type AskUserOutcome struct {
	Status  string
	Message string
}

func (u AskUserOutcome) Error() string { return u.Message }

type AskUserRequest struct {
	SessionID     string
	AppID         string
	UserID        string
	TurnID        string
	Question      string
	Content       string
	ResponseType  string
	Choices       []string
	Recommended   string
	AllowMultiple bool
	AllowCustom   bool
	MinSelect     int
	MaxSelect     int
	// Connector, with ResponseType "connect": the connector the person is
	// asked to sign into (request_connection).
	Connector string
	// SecretKey, with ResponseType "secret": the app secret the person types
	// into a masked field; the client stores it, the agent never sees it.
	SecretKey   string
	HelpURL     string
	Default     string
	Placeholder string
	Multiline   bool
	Form        []map[string]any
	// Steps carries a structured plan when ResponseType == "plan": each entry is
	// {title, detail?}. Drives the workspace Plan tab (a TideRT primitive) and
	// the approve/request-changes banner.
	Steps       []map[string]any
	TimeoutSecs float64
	// ApproveLabel / DenyLabel name the two buttons of an approval or a plan
	// in the user's language ("Lancer l'équipe" / "Pas encore").
	ApproveLabel string
	DenyLabel    string
	// AcceptFiles: the agent lets the person answer with photos or files; the
	// client offers to attach them, and they land in attachments/.
	AcceptFiles bool
}

type SkillLoader interface {
	Load(ctx context.Context, appID, userID, command string) (SkillEntry, error)
}

type SkillEntry struct {
	Command     string
	Description string
	Content     string
	Dir         string
	// Updated is when the user last changed the skill, empty for an app's skill.
	Updated string
}

// UserSkills lists the skills a user wrote for an app, without their content,
// sorted by command. It is asked on every turn and answers from memory; an app
// that does not allow user skills has none.
type UserSkills interface {
	UserSkills(appID, userID string) []SkillEntry
}

type BackgroundManager interface {
	Launch(ctx context.Context, req LaunchRequest) (taskID string, err error)
	Status(ctx context.Context, sessionID, taskID string) (BackgroundStatus, error)
	Wait(ctx context.Context, sessionID, taskID string, timeoutSecs float64) (BackgroundStatus, error)
	Cancel(ctx context.Context, sessionID, taskID string) error
	List(ctx context.Context, sessionID string) ([]BackgroundStatus, error)
}

type LaunchRequest struct {
	SessionID  string
	AppID      string
	UserID     string
	AgentID    string
	Tool       string
	Args       map[string]any
	NotifyWhen string
}

type BackgroundStatus struct {
	TaskID    string `json:"task_id"`
	Name      string `json:"name"`
	State     string `json:"state"`
	Result    any    `json:"result,omitempty"`
	Error     string `json:"error,omitempty"`
	StartedAt int64  `json:"started_at_unix,omitempty"`
	Log       string `json:"log,omitempty"`
}

// EventWaiter lets the wait tool block until a meaningful event lands on the
// session (a sub-agent finished, a background task ended, the user sent a
// message mid-turn), or a timeout. Injected by the daemon, which owns the event
// bus - this package stays decoupled from it. cancel unsubscribes; it is always
// safe to call.
type EventWaiter interface {
	Subscribe(sessionID string, cb func(sessionstore.Event)) (cancel func(), err error)
}
