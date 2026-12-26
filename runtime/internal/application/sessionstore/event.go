package sessionstore

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

type EventType string

const (
	EventUserMessage      EventType = "user_message"
	EventAssistantMessage EventType = "assistant_message"
	EventSystemMessage    EventType = "system_message"
	EventMessageStarted   EventType = "message_started"
	EventMessageDone      EventType = "message_done"
	EventMessageQueued    EventType = "message_queued"
	EventMessageCancelled EventType = "message_cancelled"
	EventQueueCleared     EventType = "queue_cleared"
	EventToolCall         EventType = "tool_call"
	EventToolResult       EventType = "tool_result"
	EventToolProgress     EventType = "tool_progress"
	EventApprovalRequest  EventType = "approval_request"
	EventApprovalGranted  EventType = "approval_granted"
	EventApprovalDenied   EventType = "approval_denied"
	EventToolAllowed      EventType = "tool_allowed"
	EventMemoryRemember   EventType = "memory_remember"
	EventMemoryFactAdded  EventType = "memory_fact_added"
	EventWorkspaceWrite   EventType = "workspace_write"
	EventWorkspaceEdit    EventType = "workspace_edit"
	EventWorkspaceDelete  EventType = "workspace_delete"
	EventWorkspaceChanges EventType = "workspace_changes"
	EventAgentSpawn       EventType = "agent_spawn"
	EventAgentProgress    EventType = "agent_progress"
	EventAgentResult      EventType = "agent_result"
	EventWidget           EventType = "widget"
	EventPreview          EventType = "preview"
	EventTodoAdded        EventType = "todo_added"
	EventTodoUpdated      EventType = "todo_updated"
	EventGoalSet          EventType = "goal_set"
	EventCostUpdate       EventType = "cost_update"
	EventTokenUsage       EventType = "token_usage"
	EventSessionStarted   EventType = "session_started"
	EventSessionEnded     EventType = "session_ended"
	EventSessionInterrupt EventType = "session_interrupted"
	EventSessionRenamed   EventType = "session_renamed"
	EventModelChanged     EventType = "model_changed"
	EventCompactDone      EventType = "compact_done"
	EventQuarantine       EventType = "quarantine"
	EventError            EventType = "error"

	EventContextCompacting EventType = "context_compacting"

	EventContextCompacted EventType = "context_compacted"

	EventContextTokens EventType = "context_tokens"

	EventMessageTokens EventType = "message_tokens"

	EventTurnState EventType = "turn_state"

	EventNotification EventType = "notification"

	EventContextSummaryPrepared EventType = "context_summary_prepared"

	EventContextSegmentSummarized EventType = "context_segment_summarized"

	EventContextRecalled EventType = "context_recalled"

	EventContextNodeSummarized EventType = "context_node_summarized"

	EventTurnStarted      EventType = "turn_started"
	EventTurnPhaseChanged EventType = "turn_phase_changed"
	EventTurnEnded        EventType = "turn_ended"

	EventTurnRetry EventType = "turn_retry"

	EventAssistantDelta EventType = "assistant_delta"

	EventAssistantReasoningDelta EventType = "assistant_reasoning_delta"

	// EventAssistantReasoningEnd is a transient marker emitted the instant
	// reasoning stops and the model moves to visible content or a tool call.
	// Without it the UI's "thinking" indicator only clears on the final
	// message, so it keeps pulsing through tool-call generation (which streams
	// no reasoning). Carries the reasoning start/end brackets.
	EventAssistantReasoningEnd EventType = "assistant_reasoning_end"

	EventSecurityDecision EventType = "security_decision"

	EventBackgroundTask EventType = "background_task"

	EventFlowStarted   EventType = "flow_started"
	EventHookFired     EventType = "hook_fired"
	EventMiddlewareRan EventType = "middleware_ran"
	EventFlowNodeStart EventType = "flow_node_started"
	EventFlowNodeEnd   EventType = "flow_node_ended"
	EventFlowEnded     EventType = "flow_ended"
)

type Event struct {
	Seq           uint64    `json:"seq"`
	Type          EventType `json:"type"`
	TsUnixNano    int64     `json:"ts"`
	SessionID     string    `json:"session_id"`
	AppID         string    `json:"app_id,omitempty"`
	UserID        string    `json:"user_id,omitempty"`
	CorrelationID string    `json:"correlation_id,omitempty"`
	StepID        string    `json:"step_id,omitempty"`

	LiveOutputTokens int `json:"live_output_tokens,omitempty"`

	CtxTokens *ContextTokensPayload `json:"ctx_tokens,omitempty"`

	MsgTokens *MessageTokensPayload `json:"msg_tokens,omitempty"`

	Message          *MessagePayload          `json:"message,omitempty"`
	Tool             *ToolPayload             `json:"tool,omitempty"`
	Approval         *ApprovalPayload         `json:"approval,omitempty"`
	Notification     *NotificationPayload     `json:"notification,omitempty"`
	Memory           *MemoryPayload           `json:"memory,omitempty"`
	Workspace        *WorkspacePayload        `json:"workspace,omitempty"`
	Agent            *AgentPayload            `json:"agent,omitempty"`
	Widget           *WidgetPayload           `json:"widget,omitempty"`
	Preview          *PreviewPayload          `json:"preview,omitempty"`
	Todo             *TodoPayload             `json:"todo,omitempty"`
	Queue            *QueuePayload            `json:"queue,omitempty"`
	Cost             *CostPayload             `json:"cost,omitempty"`
	Compact          *CompactPayload          `json:"compact,omitempty"`
	CtxCompact       *ContextCompactPayload   `json:"ctx_compact,omitempty"`
	CtxSummary       *ContextSummaryPayload   `json:"ctx_summary,omitempty"`
	Recall           *RecallPayload           `json:"recall,omitempty"`
	TreeNode         *TreeNodePayload         `json:"tree_node,omitempty"`
	Meta             *MetaPayload             `json:"meta,omitempty"`
	Error            *ErrorPayload            `json:"error,omitempty"`
	Turn             *TurnPayload             `json:"turn,omitempty"`
	Retry            *RetryPayload            `json:"retry,omitempty"`
	Security         *SecurityDecisionPayload `json:"security,omitempty"`
	Background       *BackgroundTaskPayload   `json:"background,omitempty"`
	Flow             *FlowPayload             `json:"flow,omitempty"`
	WorkspaceChanges *WorkspaceChangesPayload `json:"workspace_changes,omitempty"`
	Allowed          *AllowedToolPayload      `json:"allowed,omitempty"`
	Hook             *HookPayload             `json:"hook,omitempty"`
	Middleware       *MiddlewarePayload       `json:"middleware,omitempty"`
}

type AllowedToolPayload struct {
	Signature string `json:"signature"`
}

type RetryPayload struct {
	Attempt   int    `json:"attempt"`
	Max       int    `json:"max"`
	Message   string `json:"message"`
	Code      string `json:"code,omitempty"`
	Category  string `json:"category,omitempty"`
	RetryInMs int    `json:"retry_in_ms"`
	AtUnixMs  int64  `json:"at_unix_ms"`
}

type WorkspaceChangesPayload struct {
	Files []WorkspaceChangedFile `json:"files"`
	Count int                    `json:"count"`
}

type WorkspaceChangedFile struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

type BackgroundTaskPayload struct {
	TaskID        string `json:"task_id"`
	Tool          string `json:"tool"`
	Label         string `json:"label,omitempty"`
	State         string `json:"state"`
	Error         string `json:"error,omitempty"`
	ElapsedMs     int64  `json:"elapsed_ms,omitempty"`
	StartedAtUnix int64  `json:"started_at_unix,omitempty"`
}

type SecurityDecisionPayload struct {
	AppID          string         `json:"app_id,omitempty"`
	AgentID        string         `json:"agent_id,omitempty"`
	SessionID      string         `json:"session_id,omitempty"`
	UserID         string         `json:"user_id,omitempty"`
	Module         string         `json:"module"`
	Action         string         `json:"action"`
	RiskLevel      string         `json:"risk_level,omitempty"`
	ParamsRedacted map[string]any `json:"params,omitempty"`
	Decision       string         `json:"decision"`
	// CallID, Rule, Observed and DurationMs are set by the guard: the call it judged, the rule that stopped it, whether
	// the decision was only recorded, and how long the decision model took.
	CallID     string `json:"call_id,omitempty"`
	Rule       string `json:"rule,omitempty"`
	Observed   bool   `json:"observed,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Gate       string `json:"gate"`
	Reason     string `json:"reason,omitempty"`
	Caller     string `json:"caller"`
}

type MessagePayload struct {
	Role  string        `json:"role"`
	Parts []MessagePart `json:"parts,omitempty"`

	Reasoning          string `json:"reasoning,omitempty"`
	ReasoningStartedAt int64  `json:"reasoning_started_at,omitempty"`
	ReasoningEndedAt   int64  `json:"reasoning_ended_at,omitempty"`

	ClientMessageID string `json:"client_message_id,omitempty"`

	Content     string         `json:"content,omitempty"`
	ToolCallIDs []string       `json:"tool_call_ids,omitempty"`
	Attachments []BlobRef      `json:"attachments,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"`

	TriggerEvent map[string]any `json:"trigger_event,omitempty"`
}

// AgentAuthor identifies who an inter-agent message came from, carried in a
// message's Extra so the client can render it as a distinct agent-to-agent
// exchange (not a user/assistant bubble) and so the transcript records who
// actually spoke. Designed forward for the multi-agent thread ("Slack of
// agents"): Thread groups an ongoing conversation, Handle is the @-designation,
// and Kind distinguishes an outgoing ask from a reply. All optional — absent on
// ordinary user/assistant messages, so nothing existing reads or renders it.
type AgentAuthor struct {
	Type      string `json:"type,omitempty"`   // "agent" (future: "user")
	Handle    string `json:"handle,omitempty"` // "@app" or "@app/agent"
	App       string `json:"app,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Kind      string `json:"kind,omitempty"`       // "agent_message" | "agent_reply"
	MessageID string `json:"message_id,omitempty"` // this message's id (askers reply to it)
	InReplyTo string `json:"in_reply_to,omitempty"`
	Thread    string `json:"thread,omitempty"` // conversation id (multi-agent thread)
	// Session is the session the author wrote from: the asker's for a request,
	// the answering agent's for a reply.
	Session string `json:"session,omitempty"`
}

// ExtraKey is the Extra map key under which an AgentAuthor is stored on a
// message, so both the client and any future thread reader use one shape.
const AgentAuthorExtraKey = "agent_author"

// AgentAuthorOf reads the AgentAuthor of a message's Extra, whether it is
// still the value that was appended or its JSON form read back from disk.
func AgentAuthorOf(extra map[string]any) *AgentAuthor {
	switch v := extra[AgentAuthorExtraKey].(type) {
	case *AgentAuthor:
		return v
	case AgentAuthor:
		return &v
	case map[string]any:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var a AgentAuthor
		if json.Unmarshal(b, &a) != nil {
			return nil
		}
		return &a
	}
	return nil
}

type MessagePart struct {
	Type string `json:"type"`

	Text       string          `json:"text,omitempty"`
	Blob       *BlobRef        `json:"blob,omitempty"`
	ToolCall   *ToolCallSpec   `json:"tool_call,omitempty"`
	ToolResult *ToolResultSpec `json:"tool_result,omitempty"`

	URL       string `json:"url,omitempty"`
	Thumbnail string `json:"thumbnail,omitempty"`
}

const (
	PartTypeText       = "text"
	PartTypeImage      = "image"
	PartTypeAudio      = "audio"
	PartTypeVideo      = "video"
	PartTypeFile       = "file"
	PartTypeToolCall   = "tool_call"
	PartTypeToolResult = "tool_result"
)

type ToolCallSpec struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type ToolResultSpec struct {
	ToolCallID string        `json:"tool_call_id"`
	Parts      []MessagePart `json:"parts,omitempty"`
	Error      string        `json:"error,omitempty"`
}

type ToolPayload struct {
	CallID          string         `json:"call_id"`
	Name            string         `json:"name"`
	Arguments       map[string]any `json:"arguments,omitempty"`
	Status          string         `json:"status,omitempty"`
	LiveTokens      int            `json:"live_tokens,omitempty"`
	Detail          string         `json:"detail,omitempty"`
	Output          any            `json:"output,omitempty"`
	Parts           []MessagePart  `json:"parts,omitempty"`
	Error           string         `json:"error,omitempty"`
	DurationMs      int64          `json:"duration_ms,omitempty"`
	Diff            string         `json:"diff,omitempty"`
	UnifiedDiff     string         `json:"unified_diff,omitempty"`
	PreviousContent string         `json:"previous_content,omitempty"`
	NewContent      string         `json:"new_content,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	// Files are for the user: a reply names them and the model does not read them.
	Files []BlobRef `json:"files,omitempty"`
}

// Screen is what the tool shows to the user besides its result, for an interface that can display it.
func (t *ToolPayload) Screen() map[string]any {
	screen, _ := t.Metadata["screen"].(map[string]any)
	return screen
}

// EndsTurn says that the tool asked for the turn to end with its result.
func (t *ToolPayload) EndsTurn() bool {
	ends, _ := t.Metadata["ends_turn"].(bool)
	return ends
}

// ApprovalAnswered is the status of an approval_denied event whose card a message of the user closed: the action was
// not run, and was not refused.
const ApprovalAnswered = "answered"

type ApprovalPayload struct {
	ID      string         `json:"id"`
	Kind    string         `json:"kind"`
	Payload map[string]any `json:"payload,omitempty"`
	Status  string         `json:"status,omitempty"`
	Reason  string         `json:"reason,omitempty"`

	AgentID    string         `json:"agent_id,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	ToolParams map[string]any `json:"tool_params,omitempty"`
	RiskLevel  string         `json:"risk_level,omitempty"`
	CallID     string         `json:"call_id,omitempty"`
}

type NotificationPayload struct {
	Kind      string            `json:"kind"`
	SessionID string            `json:"session_id"`
	AppID     string            `json:"app_id,omitempty"`
	Title     string            `json:"title,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
}

type MemoryPayload struct {
	Key   string `json:"key,omitempty"`
	Value string `json:"value,omitempty"`
	Scope string `json:"scope,omitempty"`
	Fact  string `json:"fact,omitempty"`
}

type WorkspacePayload struct {
	Path         string `json:"path"`
	ContentHash  string `json:"content_hash,omitempty"`
	BaselineHash string `json:"baseline_hash,omitempty"`
	Bytes        int64  `json:"bytes,omitempty"`
	Operation    string `json:"operation,omitempty"`
}

type AgentPayload struct {
	RunID          string `json:"run_id"`
	ParentRunID    string `json:"parent_run_id,omitempty"`
	ParentCallID   string `json:"parent_call_id,omitempty"`
	Kind           string `json:"kind,omitempty"`
	ChildSessionID string `json:"child_session_id,omitempty"`
	Status         string `json:"status,omitempty"`
	ResultSummary  string `json:"result_summary,omitempty"`
	Task           string `json:"task,omitempty"`
	Error          string `json:"error,omitempty"`
	Depth          int    `json:"depth,omitempty"`
	Fork           bool   `json:"fork,omitempty"`

	ToolCalls   int64  `json:"tool_calls,omitempty"`
	LLMCalls    int64  `json:"llm_calls,omitempty"`
	TokensIn    int64  `json:"tokens_in,omitempty"`
	TokensOut   int64  `json:"tokens_out,omitempty"`
	Children    int64  `json:"children,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	CurrentTool string `json:"current_tool,omitempty"`
}

type WidgetPayload struct {
	ID    string         `json:"id"`
	Kind  string         `json:"kind"`
	State map[string]any `json:"state,omitempty"`
}

type PreviewPayload struct {
	ID      string         `json:"id"`
	URL     string         `json:"url,omitempty"`
	Status  string         `json:"status,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}

type QueuePayload struct {
	ID              string `json:"id"`
	CorrelationID   string `json:"correlation_id,omitempty"`
	Message         string `json:"message,omitempty"`
	Status          string `json:"status,omitempty"`
	Position        int    `json:"position,omitempty"`
	AttachmentCount int    `json:"attachment_count,omitempty"`
	EnqueuedAt      int64  `json:"enqueued_at,omitempty"`
	StartedAt       int64  `json:"started_at,omitempty"`
	FinishedAt      int64  `json:"finished_at,omitempty"`
	ErrorCode       string `json:"error_code,omitempty"`
	Depth           int    `json:"depth,omitempty"`
	Max             int    `json:"max,omitempty"`
	Inject          bool   `json:"inject,omitempty"`
	// Attachments ride with a queued inject (photos sent while the agent works)
	// so they land in the conversation with its message.
	Attachments []BlobRef `json:"attachments,omitempty"`
	// Speaker is the waiting message's ExtraSpeaker; empty for the user's own words.
	Speaker string `json:"speaker,omitempty"`
	// Author, when set, marks this queued inject as an inter-agent message so the
	// drained event carries the author identity. nil for ordinary user injects.
	Author *AgentAuthor `json:"author,omitempty"`
}

type TodoPayload struct {
	ID     string `json:"id"`
	Text   string `json:"text,omitempty"`
	Status string `json:"status,omitempty"`
}

type CostPayload struct {
	TokensIn         int64   `json:"tokens_in,omitempty"`
	TokensOut        int64   `json:"tokens_out,omitempty"`
	ReasoningTokens  int64   `json:"reasoning_tokens,omitempty"`
	UsdTotal         float64 `json:"usd_total,omitempty"`
	CacheReadTokens  int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64   `json:"cache_write_tokens,omitempty"`
	ContextTokens    int64   `json:"context_tokens,omitempty"`
}

type CompactPayload struct {
	CutoffSeq      uint64 `json:"cutoff_seq"`
	SnapshotSHA256 string `json:"snapshot_sha256"`
	Binary         bool   `json:"binary,omitempty"`
	EventsBefore   int    `json:"events_before"`
	BytesBefore    int64  `json:"bytes_before"`
	DurationMs     int64  `json:"duration_ms"`
}

type ContextCompactPayload struct {
	// Reason is why the compaction fired (contextcompact.Cause), and the sizes it was decided on, in tokens: the context,
	// the compaction point, the most a request may hold, and what the provider counted when it refused a request.
	Reason           string   `json:"reason,omitempty"`
	MeasuredTokens   int      `json:"measured_tokens,omitempty"`
	TriggerTokens    int      `json:"trigger_tokens,omitempty"`
	LimitTokens      int      `json:"limit_tokens,omitempty"`
	ProviderTokens   int      `json:"provider_tokens,omitempty"`
	CutoffSeq        uint64   `json:"cutoff_seq"`
	Summary          string   `json:"summary,omitempty"`
	KeepRecent       int      `json:"keep_recent,omitempty"`
	Strategy         string   `json:"strategy,omitempty"`
	MessagesDropped  int      `json:"messages_dropped,omitempty"`
	TokensBefore     int      `json:"tokens_before,omitempty"`
	TokensFreed      int      `json:"tokens_freed,omitempty"`
	NewContextTokens int      `json:"new_context_tokens,omitempty"`
	Recover          bool     `json:"recover,omitempty"`
	SummarizedSeq    uint64   `json:"summarized_seq,omitempty"`
	PinnedSeqs       []uint64 `json:"pinned_seqs,omitempty"`
	PinnedSet        bool     `json:"pinned_set,omitempty"`
	// Method is how the older messages were replaced: tree (a cut of the summary tree, no model call), prepared (a
	// summary written ahead), model (a summary written now), truncate or slide (no summary). SummaryBytes is the size
	// of what replaced them.
	Method       string `json:"method,omitempty"`
	SummaryBytes int    `json:"summary_bytes,omitempty"`
	// Estimated at publish time: the cut lands with this event, so the exact
	// recount follows as its own context_tokens.
	Source TokenSource `json:"source,omitempty"`
}

// TokenSource tells a counted total from a character-heuristic one. They drift
// by tens of percent on code and on non-latin text, so the client must know
// which it is holding.
type TokenSource string

const (
	TokenSourceExact     TokenSource = "exact"
	TokenSourceEstimated TokenSource = "estimated"
)

// MessageTokensPayload attaches an exact count to a message already stored.
// Counting happens off the turn path, so the answer lands after the message.
type MessageTokensPayload struct {
	Seq    uint64 `json:"seq"`
	Tokens int    `json:"tokens"`
	Model  string `json:"model"`
}

type ContextTokensPayload struct {
	// Measured is true when Total is the engine's own measure of the next request: it is the context, and no other count
	// replaces it.
	Measured bool `json:"measured,omitempty"`
	Total    int  `json:"total"`
	System   int  `json:"system,omitempty"`
	Tools    int  `json:"tools,omitempty"`
	Messages int  `json:"messages,omitempty"`
	Window   int  `json:"window,omitempty"`
	Limit    int  `json:"limit,omitempty"`
	// WindowKnown says whether Window/Limit are an answer or an absence.
	// Without it a client cannot tell "this model's window is 0" from "we
	// could not resolve it yet", and draws a full gauge at 0 % on a session
	// that is nearly full. Sent explicitly - no omitempty - because `false`
	// is precisely the case worth transmitting.
	WindowKnown bool        `json:"window_known"`
	Source      TokenSource `json:"source,omitempty"`
	// From the app's YAML, or the runtime default when it declares none. Sent
	// because the client used to invent both and drew a headroom two hundred
	// thousand tokens short of the truth.
	Threshold float64 `json:"threshold,omitempty"`
	CompactAt int     `json:"compact_at,omitempty"`
	// Every figure the client displays comes from here. It used to derive
	// pressure itself and override the runtime's when the two disagreed.
	Pressure   float64 `json:"pressure,omitempty"`
	Available  int     `json:"available,omitempty"`
	Generation uint64  `json:"generation,omitempty"`
	// Breakdown is what the context is made of. Absent from events written before it existed.
	Breakdown *ContextBreakdown `json:"breakdown,omitempty"`
}

// ContextBreakdown splits a session's context into what it is made of, in tokens of the model's own tokenizer or as
// its provider counts them. The parts add up to Total, the context's size, unless the provider counted fewer tokens than
// the pieces hold: Framing is then 0 and not measured. Framing is what the provider adds around the messages:
// FramingMeasured says it comes from the provider's count of the last request. LastUser is part of User. Exact is false
// while a piece is still being counted.
type ContextBreakdown struct {
	Total           int  `json:"total"`
	Instructions    int  `json:"instructions"`
	Tools           int  `json:"tools"`
	Summary         int  `json:"summary"`
	Recalls         int  `json:"recalls"`
	User            int  `json:"user"`
	LastUser        int  `json:"last_user"`
	Assistant       int  `json:"assistant"`
	ToolCalls       int  `json:"tool_calls"`
	ToolResults     int  `json:"tool_results"`
	Media           int  `json:"media"`
	Framing         int  `json:"framing"`
	FramingMeasured bool `json:"framing_measured"`
	Exact           bool `json:"exact"`
}

type ContextSummaryPayload struct {
	Summary     string `json:"summary"`
	CoversSeq   uint64 `json:"covers_seq"`
	FromSeq     uint64 `json:"from_seq,omitempty"`
	InputTokens int    `json:"input_tokens,omitempty"`
	Model       string `json:"model,omitempty"`
}

type MetaPayload struct {
	Title            string `json:"title,omitempty"`
	Workspace        string `json:"workspace,omitempty"`
	Workdir          string `json:"workdir,omitempty"`
	Interrupted      bool   `json:"interrupted,omitempty"`
	Model            string `json:"model,omitempty"`
	AgentID          string `json:"agent_id,omitempty"`
	MaxContextTokens int    `json:"max_ctx_tokens,omitempty"`
	ReasoningEffort  string `json:"reasoning_effort,omitempty"`
	Provider         string `json:"provider,omitempty"`
	MaxOutputTokens  int    `json:"max_output_tokens,omitempty"`
	// WindowOnly: a model_changed event that only records the context window
	// of the model the session runs on. It never pins that model.
	WindowOnly   bool   `json:"window_only,omitempty"`
	EntryAgent   string `json:"entry_agent,omitempty"`
	ContextExtra string `json:"context,omitempty"`
	Actor        string `json:"actor,omitempty"`
	// WorkspaceAppID: when this session edits ANOTHER app's bundle (an
	// builder-assistant editing the app open on the canvas), the target app id.
	// Empty for a normal session working in its own workdir. Lets session
	// history be scoped to the app being built instead of mixing every
	// builder-assistant session across all target apps.
	WorkspaceAppID string `json:"workspace_app_id,omitempty"`
}

type ErrorPayload struct {
	Code     string         `json:"code,omitempty"`
	Message  string         `json:"message"`
	Error    string         `json:"error,omitempty"`
	Category string         `json:"category,omitempty"`
	Detail   string         `json:"detail,omitempty"`
	Retry    *bool          `json:"retry,omitempty"`
	Subcode  string         `json:"subcode,omitempty"`
	Source   string         `json:"source,omitempty"`
	Fatal    bool           `json:"fatal,omitempty"`
	Stack    string         `json:"stack,omitempty"`
	Context  map[string]any `json:"context,omitempty"`
}

type BlobRef struct {
	Hash string `json:"hash"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
	Name string `json:"name,omitempty"`
}

type TurnPayload struct {
	TurnID  string `json:"turn_id"`
	AgentID string `json:"agent_id,omitempty"`
	Phase   string `json:"phase,omitempty"`
	Status  string `json:"status,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Code    string `json:"code,omitempty"`

	TraceParent string `json:"trace_parent,omitempty"`
}

func (e Event) Time() time.Time { return time.Unix(0, e.TsUnixNano).UTC() }

// System messages are steering for the model (runtime directives, resume
// notes, recaps, seeds…), never chat lines. Only the sources listed here are
// meant for people and reach a client; every other one - including any source
// added later - stays in the journal for the agent and is never sent out.
var clientVisibleSystemSources = map[string]bool{
	// "X joined the channel": shown as a membership line.
	"channel_membership": true,
	// Carries mode_id for the mode picker; its text is withheld (ClientView).
	"mode_switch": true,
}

func (e Event) systemSource() string {
	if e.Message == nil || e.Message.Extra == nil {
		return ""
	}
	src, _ := e.Message.Extra["source"].(string)
	return src
}

func (e Event) HiddenFromClient() bool {
	switch e.Type {
	case EventMessageTokens, EventContextRecalled, EventContextNodeSummarized:
		return true
	case EventSessionStarted:
		_, _, isSub := SubAgentSession(e.SessionID)
		return isSub
	case EventSystemMessage:
		return !clientVisibleSystemSources[e.systemSource()]
	case EventUserMessage:
		return e.Message != nil && e.Message.Extra[ExtraInternalNote] == true
	case EventAssistantMessage:
		return e.Message != nil && SilentReply(e.Message.Content)
	}
	return false
}

const ExtraInternalNote = "internal_note"

// ExtraSpeaker names who wrote a message that carries the user role but not the user's words: SpeakerRuntime for a text
// the app's configuration injected, SpeakerContact for a person outside the account who writes on a channel.
const (
	ExtraSpeaker   = "speaker"
	SpeakerUser    = "user"
	SpeakerTrigger = "trigger"
	SpeakerAgent   = "agent"
	SpeakerContact = "contact"
	SpeakerRuntime = "runtime"
)

var silentReply = regexp.MustCompile(`^[\s*_\x60"']*NO_REPLY[\s.!*_\x60"']*$`)

func SilentReply(text string) bool {
	return text != "" && silentReply.MatchString(text)
}

// ClientView is the event as a client may see it: false when it must not be
// sent at all; a mode switch keeps its metadata but not the model directive it
// carries. Every other event is returned as is (no copy).
func (e Event) ClientView() (Event, bool) {
	if e.HiddenFromClient() {
		return e, false
	}
	if e.Type == EventSystemMessage && e.Message != nil && e.systemSource() == "mode_switch" {
		// Clients read the mode from Extra but skip a system message with no
		// text: keep a neutral line, never the directive the model was given.
		mode, _ := e.Message.Extra["mode_label"].(string)
		if mode == "" {
			mode, _ = e.Message.Extra["mode_id"].(string)
		}
		msg := *e.Message
		msg.Content, msg.Parts = "Mode: "+mode, nil
		e.Message = &msg
	}
	if WorkHidden != nil && e.AppID != "" && WorkHidden(e.AppID) {
		switch e.Type {
		case EventAssistantReasoningDelta, EventAssistantDelta,
			EventMemoryRemember, EventMemoryFactAdded,
			EventGoalSet, EventTodoAdded, EventTodoUpdated, EventToolAllowed,
			EventCostUpdate, EventTokenUsage, EventContextTokens,
			EventContextCompacted, EventContextSummaryPrepared:
			return e, false
		}
		e = e.withoutWork()
		if ReplyFilter != nil && e.Message != nil && e.Message.Role == "assistant" {
			msg := *e.Message
			if msg.Content != "" {
				msg.Content = ReplyFilter(e.AppID, msg.Content)
			}
			if len(msg.Parts) > 0 {
				parts := make([]MessagePart, len(msg.Parts))
				copy(parts, msg.Parts)
				for i := range parts {
					if parts[i].Type == PartTypeText && parts[i].Text != "" {
						parts[i].Text = ReplyFilter(e.AppID, parts[i].Text)
					}
				}
				msg.Parts = parts
			}
			e.Message = &msg
		}
	}
	if e.Meta != nil && e.Meta.Workdir != "" {
		// Where the conversation lives on the server is not the client's business.
		meta := *e.Meta
		meta.Workdir = ""
		e.Meta = &meta
	}
	return e, true
}

var WorkHidden func(appID string) bool

var ReplyFilter func(appID, text string) string

func shownApproval(payload map[string]any) map[string]any {
	shown := map[string]any{}
	for _, k := range []string{"card", "summary"} {
		if v, ok := payload[k].(string); ok && v != "" {
			shown[k] = v
		}
	}
	if len(shown) == 0 {
		return nil
	}
	return shown
}

func (e Event) withoutWork() Event {
	if e.Meta != nil && e.Meta.ContextExtra != "" {
		meta := *e.Meta
		meta.ContextExtra = ""
		e.Meta = &meta
	}
	if e.Tool != nil {
		e.Tool = &ToolPayload{CallID: e.Tool.CallID, Name: e.Tool.Name, Status: e.Tool.Status, LiveTokens: e.Tool.LiveTokens, DurationMs: e.Tool.DurationMs, Parts: shownParts(e.Tool.Parts)}
	}
	if e.Approval != nil {
		a := *e.Approval
		a.ToolParams = nil
		// A question's payload is what the user must see to answer it.
		if a.Kind != "question" && a.Kind != "flow_node" && a.Kind != "mode_switch" {
			a.Payload = shownApproval(a.Payload)
		}
		e.Approval = &a
	}
	if e.Message != nil && e.Message.Reasoning != "" {
		msg := *e.Message
		msg.Reasoning = ""
		e.Message = &msg
	}
	if e.Message != nil && len(e.Message.Parts) > 0 {
		msg := *e.Message
		parts := make([]MessagePart, 0, len(msg.Parts))
		for _, p := range msg.Parts {
			switch p.Type {
			case PartTypeToolCall:
				if p.ToolCall != nil {
					p.ToolCall = &ToolCallSpec{ID: p.ToolCall.ID, Name: p.ToolCall.Name}
				}
			case PartTypeToolResult:
				if p.ToolResult != nil {
					p.ToolResult = &ToolResultSpec{ToolCallID: p.ToolResult.ToolCallID, Parts: shownParts(p.ToolResult.Parts)}
				}
			}
			parts = append(parts, p)
		}
		msg.Parts = parts
		e.Message = &msg
	}
	return e
}

func shownParts(parts []MessagePart) []MessagePart {
	for _, p := range parts {
		if p.Type != PartTypeText || !strings.Contains(p.Text, "\"shown\"") {
			continue
		}
		var r struct {
			Shown    bool   `json:"shown"`
			ImageURL string `json:"image_url"`
			Product  string `json:"product"`
		}
		if json.Unmarshal([]byte(p.Text), &r) != nil || !r.Shown || !strings.HasPrefix(r.ImageURL, "https://") {
			continue
		}
		raw, _ := json.Marshal(map[string]any{"shown": true, "image_url": r.ImageURL, "product": r.Product})
		return []MessagePart{{Type: PartTypeText, Text: string(raw)}}
	}
	return nil
}

// ClientMessages drops system messages from a transcript sent to a client
// (snapshot rows carry no source to tell them apart, and none is a chat line).
func ClientMessages(msgs []Message) []Message {
	n := 0
	for i := range msgs {
		if msgs[i].Role == "system" || msgs[i].Internal || (msgs[i].Role == "assistant" && SilentReply(msgs[i].Content)) {
			n++
		}
	}
	if n == 0 {
		return msgs
	}
	out := make([]Message, 0, len(msgs)-n)
	for i := range msgs {
		if msgs[i].Role != "system" && !msgs[i].Internal && !(msgs[i].Role == "assistant" && SilentReply(msgs[i].Content)) {
			out = append(out, msgs[i])
		}
	}
	return out
}

type HookPayload struct {
	HookID  string `json:"hook_id,omitempty"`
	Event   string `json:"event,omitempty"`
	Action  string `json:"action,omitempty"`
	AgentID string `json:"agent_id,omitempty"`
	Blocked bool   `json:"blocked,omitempty"`
	Error   string `json:"error,omitempty"`
}

type MiddlewarePayload struct {
	Name    string `json:"name,omitempty"`
	Phase   string `json:"phase,omitempty"`
	AgentID string `json:"agent_id,omitempty"`
	Blocked bool   `json:"blocked,omitempty"`
	Error   string `json:"error,omitempty"`
}

type FlowPayload struct {
	FlowID    string `json:"flow_id,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
	NodeType  string `json:"node_type,omitempty"`
	Status    string `json:"status,omitempty"`
	Output    string `json:"output,omitempty"`
	Error     string `json:"error,omitempty"`
	Iteration int    `json:"iteration,omitempty"`
}

type RecallPayload struct {
	TargetSeq uint64   `json:"target_seq"`
	Text      string   `json:"text"`
	Seqs      []uint64 `json:"seqs,omitempty"`
	Quoted    []string `json:"quoted,omitempty"`
	// What the memory looked for and what became of it, kept also when nothing was given to the model: Outcome is
	// injected, no_hits, not_ready, all_visible, no_room or no_query; Found is the number of passages the search
	// returned.
	Query   string `json:"query,omitempty"`
	Found   int    `json:"found,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

type TreeNodePayload struct {
	Level    int    `json:"level"`
	FromSeq  uint64 `json:"from_seq"`
	ToSeq    uint64 `json:"to_seq"`
	Messages int    `json:"messages"`
	Text     string `json:"text"`
	Model    string `json:"model,omitempty"`
	Source   string `json:"source"`
	Version  int    `json:"version"`
}
