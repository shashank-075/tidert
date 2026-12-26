package sessionstore

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type SessionState struct {
	mu sync.RWMutex

	SessionID       string
	AppID           string
	UserID          string
	StartedAtNano   int64
	EndedAtNano     int64
	LastEventTsNano int64

	FirstSeq uint64
	LastSeq  uint64

	Messages          []Message
	ToolCalls         map[string]*ToolCallState
	Approvals         map[string]*ApprovalState
	Memory            map[string]string
	Facts             []string
	AllowedSignatures []string
	Goal              string
	WorkspaceFiles    map[string]*FileState
	Todos             []Todo
	Children          []ChildAgent
	childAt           map[string]int
	childIndexed      int
	ownerID           atomic.Value
	Queue             []QueueEntry
	BackgroundTasks   []BackgroundTaskState
	Widgets           map[string]*WidgetState
	Previews          map[string]*PreviewState
	Errors            []ErrorEntry
	Compactions       []CompactionEntry

	SeenClientMsgIDs map[string]uint64

	Tools []ToolSpec

	ContextCompaction  *ContextCompactionState
	ContextCompactions int

	CompactionInflight bool

	ContextTokens           int
	ContextTokensGeneration uint64

	ContextSystemTokens  int
	ContextToolsTokens   int
	ContextMessageTokens int
	ContextBreakdown     *ContextBreakdown

	ContextProviderTokens int
	// ContextProviderSeq is the event that brought ContextProviderTokens: the provider read every message before it.
	ContextProviderSeq uint64
	// ContextMeasured is true while ContextTokens is the engine's measure of the next request.
	ContextMeasured bool

	PreparedSummary *PreparedSummaryState
	SummarySegments []SummarySegment
	Recalls         []RecallBlock
	TreeNodes       []TreeNode

	TokensIn        int64
	TokensOut       int64
	ReasoningTokens int64
	CacheReadTokens int64
	LLMCalls        int
	TurnUsage       []TurnUsage
	CurrentTurnSeq  uint64
	UsdTotal        float64

	Title                string
	Workspace            string
	Workdir              string
	WorkspaceAppID       string
	EntryAgent           string
	ContextExtra         string
	ModelOverrides       map[string]string
	ProviderOverrides    map[string]string
	OutputTokenOverrides map[string]int
	EntryModelWindow     int
	ReasoningEffort      string
	EffortOverrides      map[string]string
	TurnCount            int
	Interrupted          bool
	LastUserMessage      string

	CurrentTurnID            string
	CurrentTurnPhase         string
	CurrentTurnStartedAtNano int64

	CurrentRetry *RetryPayload

	ActiveMode string

	Closed bool

	EventCount uint64
	BytesEst   int64
	Partial    bool
}

const MaxTurnUsageEntries = 256

type TurnUsage struct {
	UserSeq         uint64 `json:"user_seq"`
	LLMCalls        int    `json:"llm_calls,omitempty"`
	TokensIn        int64  `json:"tokens_in,omitempty"`
	TokensOut       int64  `json:"tokens_out,omitempty"`
	ReasoningTokens int64  `json:"reasoning_tokens,omitempty"`
	CacheReadTokens int64  `json:"cache_read_tokens,omitempty"`
}

type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type Message struct {
	Seq                uint64         `json:"seq"`
	StepID             string         `json:"step_id,omitempty"`
	Role               string         `json:"role"`
	Parts              []MessagePart  `json:"parts,omitempty"`
	Content            string         `json:"content"`
	Reasoning          string         `json:"reasoning,omitempty"`
	ReasoningStartedAt int64          `json:"reasoning_started_at,omitempty"`
	ReasoningEndedAt   int64          `json:"reasoning_ended_at,omitempty"`
	TsUnixNano         int64          `json:"ts"`
	ToolCallIDs        []string       `json:"tool_call_ids,omitempty"`
	Attachments        []BlobRef      `json:"attachments,omitempty"`
	TriggerEvent       map[string]any `json:"trigger_event,omitempty"`
	Internal           bool           `json:"internal,omitempty"`
	// Author is the agent that wrote this message, for a message another agent
	// sent through agent messaging; nil for the user's and the agent's own.
	Author *AgentAuthor `json:"author,omitempty"`
	// WrittenBy is the message's ExtraSpeaker; read it through Speaker.
	WrittenBy string `json:"written_by,omitempty"`

	// Exact token count, and the vocabulary it was counted in. Filled once,
	// off the turn path, and never recomputed: a session's total is the sum of
	// these, so appending a message costs one message - not one session.
	// TokensModel empty means the count predates the model in use and must be
	// redone before it can be trusted.
	Tokens      int    `json:"tokens,omitempty"`
	TokensModel string `json:"tokens_model,omitempty"`
}

// Speaker says whose words a user-role message carries. Only SpeakerUser is the user: hooks, other agents, triggers and
// outside contacts also write with the user role, and none of them speaks for the user.
func (m *Message) Speaker() string {
	switch {
	case m.Role != "user":
		return m.Role
	case m.Internal:
		return SpeakerRuntime
	case m.WrittenBy != "":
		return m.WrittenBy
	case m.Author != nil:
		return SpeakerAgent
	case len(m.TriggerEvent) > 0:
		return SpeakerTrigger
	}
	return SpeakerUser
}

type ToolCallState struct {
	CallID          string         `json:"call_id"`
	Name            string         `json:"name"`
	Arguments       map[string]any `json:"arguments,omitempty"`
	Status          string         `json:"status"`
	Output          any            `json:"output,omitempty"`
	Error           string         `json:"error,omitempty"`
	StartedAt       int64          `json:"started_at,omitempty"`
	CompletedAt     int64          `json:"completed_at,omitempty"`
	StartedSeq      uint64         `json:"started_seq,omitempty"`
	CompletedSeq    uint64         `json:"completed_seq,omitempty"`
	DurationMs      int64          `json:"duration_ms,omitempty"`
	UnifiedDiff     string         `json:"unified_diff,omitempty"`
	PreviousContent string         `json:"previous_content,omitempty"`
	NewContent      string         `json:"new_content,omitempty"`
	Files           []BlobRef      `json:"files,omitempty"`
	Screen          map[string]any `json:"screen,omitempty"`
	EndsTurn        bool           `json:"ends_turn,omitempty"`
}

type ApprovalState struct {
	ID             string         `json:"id"`
	Kind           string         `json:"kind"`
	Payload        map[string]any `json:"payload,omitempty"`
	Status         string         `json:"status"`
	Reason         string         `json:"reason,omitempty"`
	RequestReason  string         `json:"request_reason,omitempty"`
	DecisionReason string         `json:"decision_reason,omitempty"`
	CreatedAt      int64          `json:"created_at"`
	ResolvedAt     int64          `json:"resolved_at,omitempty"`
	ResolvedSeq    uint64         `json:"resolved_seq,omitempty"`
	RequestSeq     uint64         `json:"request_seq,omitempty"`

	AgentID    string         `json:"agent_id,omitempty"`
	ToolName   string         `json:"tool_name,omitempty"`
	ToolParams map[string]any `json:"tool_params,omitempty"`
	RiskLevel  string         `json:"risk_level,omitempty"`
}

type FileState struct {
	Path         string `json:"path"`
	ContentHash  string `json:"content_hash"`
	BaselineHash string `json:"baseline_hash,omitempty"`
	Bytes        int64  `json:"bytes"`
	UpdatedAt    int64  `json:"updated_at"`
}

type Todo struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Status    string `json:"status"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

type QueueEntry struct {
	ID              string    `json:"id"`
	CorrelationID   string    `json:"correlation_id,omitempty"`
	Message         string    `json:"message"`
	Status          string    `json:"status"`
	Position        int       `json:"position"`
	AttachmentCount int       `json:"attachment_count,omitempty"`
	EnqueuedAt      int64     `json:"enqueued_at,omitempty"`
	StartedAt       int64     `json:"started_at,omitempty"`
	FinishedAt      int64     `json:"finished_at,omitempty"`
	ErrorCode       string    `json:"error_code,omitempty"`
	Inject          bool      `json:"inject,omitempty"`
	Attachments     []BlobRef `json:"attachments,omitempty"`
	Speaker         string    `json:"speaker,omitempty"`
	// Author marks a queued inject as an inter-agent message (nil for user injects).
	Author *AgentAuthor `json:"author,omitempty"`
}

type ChildAgent struct {
	RunID          string `json:"run_id"`
	ParentRunID    string `json:"parent_run_id,omitempty"`
	ParentCallID   string `json:"parent_call_id,omitempty"`
	Kind           string `json:"kind,omitempty"`
	ChildSessionID string `json:"child_session_id,omitempty"`
	Status         string `json:"status"`
	ResultSummary  string `json:"result_summary,omitempty"`
	Task           string `json:"task,omitempty"`
	Error          string `json:"error,omitempty"`
	Depth          int    `json:"depth,omitempty"`
	Fork           bool   `json:"fork,omitempty"`
	SpawnedAt      int64  `json:"spawned_at"`
	CompletedAt    int64  `json:"completed_at,omitempty"`
	UpdatedAt      int64  `json:"updated_at,omitempty"`

	ToolCalls   int64  `json:"tool_calls,omitempty"`
	LLMCalls    int64  `json:"llm_calls,omitempty"`
	TokensIn    int64  `json:"tokens_in,omitempty"`
	TokensOut   int64  `json:"tokens_out,omitempty"`
	Children    int64  `json:"children,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	CurrentTool string `json:"current_tool,omitempty"`
}

type BackgroundTaskState struct {
	TaskID        string `json:"task_id"`
	Tool          string `json:"tool,omitempty"`
	Label         string `json:"label,omitempty"`
	State         string `json:"state"`
	Error         string `json:"error,omitempty"`
	ElapsedMs     int64  `json:"elapsed_ms,omitempty"`
	StartedAtUnix int64  `json:"started_at_unix,omitempty"`
	UpdatedAtNano int64  `json:"updated_at,omitempty"`
}

type WidgetState struct {
	ID    string         `json:"id"`
	Kind  string         `json:"kind"`
	State map[string]any `json:"state,omitempty"`
}

type PreviewState struct {
	ID      string         `json:"id"`
	URL     string         `json:"url,omitempty"`
	Status  string         `json:"status,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}

type ErrorEntry struct {
	Seq        uint64 `json:"seq"`
	TsUnixNano int64  `json:"ts"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message"`
	Source     string `json:"source,omitempty"`
	Fatal      bool   `json:"fatal,omitempty"`
}

type CompactionEntry struct {
	Seq            uint64 `json:"seq"`
	TsUnixNano     int64  `json:"ts"`
	CutoffSeq      uint64 `json:"cutoff_seq"`
	SnapshotSHA256 string `json:"snapshot_sha256"`
	Binary         bool   `json:"binary,omitempty"`
	EventsBefore   int    `json:"events_before"`
	DurationMs     int64  `json:"duration_ms"`
}

type ContextCompactionState struct {
	CutoffSeq  uint64 `json:"cutoff_seq"`
	Summary    string `json:"summary,omitempty"`
	KeepRecent int    `json:"keep_recent,omitempty"`
	Strategy   string `json:"strategy,omitempty"`
	AtSeq      uint64 `json:"at_seq,omitempty"`
	TsUnixNano int64  `json:"ts,omitempty"`

	Recover       bool     `json:"recover,omitempty"`
	SummarizedSeq uint64   `json:"summarized_seq,omitempty"`
	PinnedSeqs    []uint64 `json:"pinned_seqs,omitempty"`
}

func (c *ContextCompactionState) SummarizedUpTo() uint64 {
	if c == nil {
		return 0
	}
	if c.Recover {
		return c.SummarizedSeq
	}
	if c.Strategy == "summarize" {
		return c.CutoffSeq
	}
	return 0
}

func cloneContextCompaction(c *ContextCompactionState) *ContextCompactionState {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

type SummarySegment struct {
	FromSeq uint64 `json:"from_seq"`
	ToSeq   uint64 `json:"to_seq"`
	Summary string `json:"summary"`
}

type PreparedSummaryState struct {
	Summary    string `json:"summary"`
	CoversSeq  uint64 `json:"covers_seq"`
	AtSeq      uint64 `json:"at_seq,omitempty"`
	TsUnixNano int64  `json:"ts,omitempty"`
}

func clonePreparedSummary(p *PreparedSummaryState) *PreparedSummaryState {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func NewSessionState(sessionID string) *SessionState {
	return &SessionState{
		SessionID:      sessionID,
		ToolCalls:      map[string]*ToolCallState{},
		Approvals:      map[string]*ApprovalState{},
		Memory:         map[string]string{},
		WorkspaceFiles: map[string]*FileState{},
		Widgets:        map[string]*WidgetState{},
		Previews:       map[string]*PreviewState{},
	}
}

func (s *SessionState) RLock() { s.mu.RLock() }

func (s *SessionState) childIndexLocked(runID string) int {
	if s.childAt == nil || s.childIndexed > len(s.Children) {
		s.childAt, s.childIndexed = make(map[string]int, len(s.Children)), 0
	}
	for ; s.childIndexed < len(s.Children); s.childIndexed++ {
		if id := s.Children[s.childIndexed].RunID; id != "" {
			if _, seen := s.childAt[id]; !seen {
				s.childAt[id] = s.childIndexed
			}
		}
	}
	if i, ok := s.childAt[runID]; ok {
		return i
	}
	return -1
}

func (s *SessionState) Child(runID string) (ChildAgent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.childIndexLocked(runID); i >= 0 {
		return s.Children[i], true
	}
	return ChildAgent{}, false
}

func (s *SessionState) owner() string {
	if v, ok := s.ownerID.Load().(string); ok {
		return v
	}
	return ""
}
func (s *SessionState) RUnlock() { s.mu.RUnlock() }

func (s *SessionState) SeenClientMessage(id string) (uint64, bool) {
	if id == "" {
		return 0, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	seq, ok := s.SeenClientMsgIDs[id]
	return seq, ok
}

func (s *SessionState) ClientMessageIDs() map[uint64]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[uint64]string, len(s.SeenClientMsgIDs))
	for id, seq := range s.SeenClientMsgIDs {
		out[seq] = id
	}
	return out
}

func (s *SessionState) CurrentRetrySnapshot() *RetryPayload {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.CurrentRetry == nil {
		return nil
	}
	cp := *s.CurrentRetry
	return &cp
}

func (s *SessionState) Snapshot() SessionSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := SessionSnapshot{
		Version:                  snapshotVersion,
		SessionID:                s.SessionID,
		AppID:                    s.AppID,
		UserID:                   s.UserID,
		StartedAtNano:            s.StartedAtNano,
		EndedAtNano:              s.EndedAtNano,
		FirstSeq:                 s.FirstSeq,
		LastSeq:                  s.LastSeq,
		CapturedAtNano:           time.Now().UnixNano(),
		Messages:                 append([]Message(nil), s.Messages...),
		ToolCalls:                cloneToolCalls(s.ToolCalls),
		Approvals:                cloneApprovals(s.Approvals),
		Memory:                   cloneStringMap(s.Memory),
		Facts:                    append([]string(nil), s.Facts...),
		AllowedSignatures:        append([]string(nil), s.AllowedSignatures...),
		Goal:                     s.Goal,
		WorkspaceFiles:           cloneFileStates(s.WorkspaceFiles),
		Todos:                    append([]Todo(nil), s.Todos...),
		Children:                 append([]ChildAgent(nil), s.Children...),
		BackgroundTasks:          append([]BackgroundTaskState(nil), s.BackgroundTasks...),
		Widgets:                  cloneWidgets(s.Widgets),
		Previews:                 clonePreviews(s.Previews),
		Errors:                   append([]ErrorEntry(nil), s.Errors...),
		Compactions:              append([]CompactionEntry(nil), s.Compactions...),
		ContextCompaction:        cloneContextCompaction(s.ContextCompaction),
		ContextCompactions:       s.ContextCompactions,
		PreparedSummary:          clonePreparedSummary(s.PreparedSummary),
		SummarySegments:          append([]SummarySegment(nil), s.SummarySegments...),
		Recalls:                  cloneRecalls(s.Recalls),
		TreeNodes:                s.TreeNodes[:len(s.TreeNodes):len(s.TreeNodes)],
		CompactionInflight:       s.CompactionInflight,
		ContextTokens:            s.ContextTokens,
		ContextTokensGeneration:  s.ContextTokensGeneration,
		ContextSystemTokens:      s.ContextSystemTokens,
		ContextToolsTokens:       s.ContextToolsTokens,
		ContextMessageTokens:     s.ContextMessageTokens,
		ContextBreakdown:         s.ContextBreakdown,
		ContextProviderTokens:    s.ContextProviderTokens,
		ContextProviderSeq:       s.ContextProviderSeq,
		ContextMeasured:          s.ContextMeasured,
		TokensIn:                 s.TokensIn,
		TokensOut:                s.TokensOut,
		ReasoningTokens:          s.ReasoningTokens,
		CacheReadTokens:          s.CacheReadTokens,
		LLMCalls:                 s.LLMCalls,
		TurnUsage:                append([]TurnUsage(nil), s.TurnUsage...),
		CurrentTurnSeq:           s.CurrentTurnSeq,
		UsdTotal:                 s.UsdTotal,
		Title:                    s.Title,
		Workspace:                s.Workspace,
		Workdir:                  s.Workdir,
		WorkspaceAppID:           s.WorkspaceAppID,
		EntryAgent:               s.EntryAgent,
		ContextExtra:             s.ContextExtra,
		ModelOverrides:           s.ModelOverrides,
		ProviderOverrides:        s.ProviderOverrides,
		OutputTokenOverrides:     s.OutputTokenOverrides,
		EntryModelWindow:         s.EntryModelWindow,
		ReasoningEffort:          s.ReasoningEffort,
		EffortOverrides:          s.EffortOverrides,
		CurrentTurnID:            s.CurrentTurnID,
		CurrentTurnPhase:         s.CurrentTurnPhase,
		CurrentTurnStartedAtNano: s.CurrentTurnStartedAtNano,
		ActiveMode:               s.ActiveMode,
		Closed:                   s.Closed,
		EventCount:               s.EventCount,
		BytesEst:                 s.BytesEst,
		Partial:                  s.Partial,
		TurnCount:                s.TurnCount,
		Interrupted:              s.Interrupted,
		LastUserMessage:          s.LastUserMessage,
	}
	return snap
}

func cloneToolCalls(in map[string]*ToolCallState) map[string]*ToolCallState {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]*ToolCallState, len(in))
	for k, v := range in {
		c := *v
		if v.Arguments != nil {
			c.Arguments = cloneAnyMap(v.Arguments)
		}
		out[k] = &c
	}
	return out
}

func cloneApprovals(in map[string]*ApprovalState) map[string]*ApprovalState {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]*ApprovalState, len(in))
	for k, v := range in {
		c := *v
		if v.Payload != nil {
			c.Payload = cloneAnyMap(v.Payload)
		}
		out[k] = &c
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneAnyMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneFileStates(in map[string]*FileState) map[string]*FileState {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]*FileState, len(in))
	for k, v := range in {
		c := *v
		out[k] = &c
	}
	return out
}

func cloneWidgets(in map[string]*WidgetState) map[string]*WidgetState {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]*WidgetState, len(in))
	for k, v := range in {
		c := *v
		if v.State != nil {
			c.State = cloneAnyMap(v.State)
		}
		out[k] = &c
	}
	return out
}

func clonePreviews(in map[string]*PreviewState) map[string]*PreviewState {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]*PreviewState, len(in))
	for k, v := range in {
		c := *v
		if v.Payload != nil {
			c.Payload = cloneAnyMap(v.Payload)
		}
		out[k] = &c
	}
	return out
}

func (c *ContextCompactionState) Pinned(seq uint64) bool {
	if c == nil {
		return false
	}
	for _, p := range c.PinnedSeqs {
		if p == seq {
			return true
		}
	}
	return false
}

type RecallBlock struct {
	TargetSeq uint64   `json:"target_seq"`
	Text      string   `json:"text"`
	Seqs      []uint64 `json:"seqs,omitempty"`
	Quoted    []string `json:"quoted,omitempty"`
	AtSeq     uint64   `json:"at_seq"`
}

func cloneRecalls(in []RecallBlock) []RecallBlock {
	if len(in) == 0 {
		return nil
	}
	out := make([]RecallBlock, len(in))
	for i, r := range in {
		out[i] = r
		out[i].Seqs = append([]uint64(nil), r.Seqs...)
	}
	return out
}

func RecallFor(recalls []RecallBlock, target uint64) (RecallBlock, bool) {
	i := sort.Search(len(recalls), func(i int) bool { return recalls[i].TargetSeq >= target })
	if i < len(recalls) && recalls[i].TargetSeq == target {
		return recalls[i], true
	}
	return RecallBlock{}, false
}

func keepRecallsInView(recalls []RecallBlock, msgs []Message) []RecallBlock {
	if len(recalls) == 0 {
		return recalls
	}
	have := make(map[uint64]struct{}, len(msgs))
	for i := range msgs {
		have[msgs[i].Seq] = struct{}{}
	}
	kept := recalls[:0]
	for _, r := range recalls {
		if _, ok := have[r.TargetSeq]; ok {
			kept = append(kept, r)
		}
	}
	return kept
}

const (
	TreeSourceOriginals = "originals"
	TreeSourceChildren  = "children"
)

type TreeNode struct {
	Level    int    `json:"level"`
	FromSeq  uint64 `json:"from_seq"`
	ToSeq    uint64 `json:"to_seq"`
	Messages int    `json:"messages"`
	Text     string `json:"text"`
	Model    string `json:"model,omitempty"`
	Source   string `json:"source"`
	Version  int    `json:"version"`
	AtSeq    uint64 `json:"at_seq"`
}

func (n TreeNode) Covers(from, to uint64) bool { return n.FromSeq == from && n.ToSeq == to }
