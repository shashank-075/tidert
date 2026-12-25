package sessionstore

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

type HistoryResponse struct {
	Messages      []HistoryMessage `json:"messages"`
	Events        []HistoryEvent   `json:"events"`
	EventCount    int              `json:"event_count"`
	EventsTotal   int              `json:"events_total"`
	EventsNextSeq uint64           `json:"events_next_seq"`
	EventsHasMore bool             `json:"events_has_more"`
	// Backward-pagination cursor (opts.Backward / before_seq): the smallest
	// seq included in this page, and whether older events remain before it.
	// Only populated for a backward request - a forward (since_seq) request
	// leaves these at their zero values, which the client never reads (it
	// only reads events_prev_seq / events_has_more_back after a before_seq
	// call - see chat.old.ts's _loadHistory / loadMoreHistory).
	EventsPrevSeq     uint64 `json:"events_prev_seq,omitempty"`
	EventsHasMoreBack bool   `json:"events_has_more_back,omitempty"`
	InstanceID        string `json:"instance_id,omitempty"`
	TurnActive        bool   `json:"turn_active"`
	PendingQueue      []any  `json:"pending_queue"`
	Title             string `json:"title,omitempty"`
	Workspace         string `json:"workspace,omitempty"`
	Workdir           string `json:"workdir,omitempty"`
	LastSeq           uint64 `json:"last_seq"`
	SnapshotCutoff    uint64 `json:"snapshot_cutoff,omitempty"`
	// True when a forward (since_seq) request's watermark predates the
	// snapshot cutoff: the events between the two were pruned from the raw
	// journal at compaction time (see compaction.go) and only exist folded
	// into the snapshot, not as replayable events. An incremental catch-up
	// spanning that gap would silently miss them - see chat.old.ts's
	// _backfillSince, which drops its stored watermark and forces a full
	// re-seed on this flag rather than trusting a partial delta.
	Truncated bool             `json:"truncated,omitempty"`
	Tools     []map[string]any `json:"tools,omitempty"`
}

type HistoryMessage struct {
	Role               string        `json:"role"`
	Content            string        `json:"content"`
	Reasoning          string        `json:"reasoning,omitempty"`
	ReasoningStartedAt int64         `json:"reasoning_started_at,omitempty"`
	ReasoningEndedAt   int64         `json:"reasoning_ended_at,omitempty"`
	Seq                uint64        `json:"seq"`
	StepID             string        `json:"step_id,omitempty"`
	Ts                 string        `json:"ts"`
	ToolCalls          []any         `json:"tool_calls,omitempty"`
	Attachments        []BlobRef     `json:"attachments,omitempty"`
	Parts              []MessagePart `json:"parts,omitempty"`
}

type HistoryEvent struct {
	// JSON key intentionally matches SocketEnvelope's "event_id" (same
	// SessionID:Seq format, see EnvelopeBuilder.Build) - the web client's
	// event_id dedup (chat.old.ts's _seenEventIds) reads that exact key on
	// BOTH the live socket envelope and this HTTP history/events response,
	// so a replayed event that a live delivery already applied gets caught
	// before it duplicates a bubble. It was "id" here until this fix, which
	// silently defeated that dedup layer for every history/backfill call.
	ID            string `json:"event_id"`
	Ts            string `json:"ts"`
	Seq           uint64 `json:"seq"`
	Kind          string `json:"kind"`
	Type          string `json:"type"`
	Payload       any    `json:"payload,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	StepID        string `json:"step_id,omitempty"`
}

type EventsResponse struct {
	Events []HistoryEvent `json:"events"`
	Count  int            `json:"count"`
	Total  int            `json:"total"`
}

type SocketEnvelope struct {
	EventID             string   `json:"event_id,omitempty"`
	Type                string   `json:"type"`
	Kind                string   `json:"kind"`
	Seq                 uint64   `json:"seq"`
	AppID               string   `json:"app_id,omitempty"`
	SessionID           string   `json:"session_id,omitempty"`
	Payload             any      `json:"payload,omitempty"`
	Ts                  string   `json:"ts"`
	Control             bool     `json:"control"`
	Capabilities        []string `json:"capabilities,omitempty"`
	UserID              string   `json:"user_id,omitempty"`
	InstanceID          string   `json:"instance_id"`
	DroppedPreBootstrap bool     `json:"_dropped_pre_bootstrap,omitempty"`

	AgentRunID    string `json:"agent_run_id,omitempty"`
	RootSessionID string `json:"root_session_id,omitempty"`
	StepID        string `json:"step_id,omitempty"`

	CorrelationID string `json:"correlation_id,omitempty"`

	LiveOutputTokens int `json:"live_output_tokens,omitempty"`
}

type ViewOptions struct {
	IncludePayload bool
	// Forward mode (default): events with Seq > StartSeq, oldest-first, capped
	// at MaxEvents - the incremental "catch me up since X" query
	// (_backfillSince's since_seq).
	StartSeq uint64
	// Backward mode (Backward=true): events with Seq < BeforeSeq (0 is the
	// "from the very end" sentinel - no upper bound), take the LAST
	// MaxEvents of those, still returned oldest-first. The "give me a page
	// ending near X" query (_loadHistory's / loadMoreHistory's before_seq) -
	// a distinct pagination direction StartSeq cannot express, since it
	// always anchors at the START of the eligible range, not the end.
	Backward   bool
	BeforeSeq  uint64
	MaxEvents  int
	InstanceID string
	// The session's actual compaction cutoff (SessionSnapshot.CutoffSeq, see
	// compaction.go) - the caller reads this off the snapshot it already
	// loaded to build the transcript, so it's passed in rather than
	// recomputed here. Used to populate the response's SnapshotCutoff (was
	// hardcoded to 0 before this) and to derive Truncated for forward
	// requests.
	SnapshotCutoff uint64
}

type EnvelopeBuilder struct {
	InstanceID   string
	Capabilities []string
}

func NewEnvelopeBuilder(instanceID string, capabilities []string) *EnvelopeBuilder {
	if instanceID == "" {
		instanceID = generateInstanceID()
	}
	return &EnvelopeBuilder{InstanceID: instanceID, Capabilities: capabilities}
}

func (b *EnvelopeBuilder) Build(ev *Event) SocketEnvelope {
	if ev == nil {
		return SocketEnvelope{}
	}
	return SocketEnvelope{
		EventID:          fmt.Sprintf("%s:%d", ev.SessionID, ev.Seq),
		Type:             string(ev.Type),
		Kind:             envelopeKindFor(ev.Type),
		Seq:              ev.Seq,
		AppID:            ev.AppID,
		SessionID:        ev.SessionID,
		Payload:          eventPayload(ev),
		Ts:               unixNanoToISO(ev.TsUnixNano),
		Control:          isControlEvent(ev.Type),
		Capabilities:     b.Capabilities,
		UserID:           ev.UserID,
		InstanceID:       b.InstanceID,
		CorrelationID:    ev.CorrelationID,
		StepID:           ev.StepID,
		LiveOutputTokens: ev.LiveOutputTokens,
	}
}

func BuildHistory(state *SessionState, messages []Message, events []Event, opts ViewOptions) *HistoryResponse {
	if state == nil {
		return &HistoryResponse{
			Messages:     []HistoryMessage{},
			Events:       []HistoryEvent{},
			PendingQueue: []any{},
			InstanceID:   opts.InstanceID,
		}
	}
	state.mu.RLock()
	defer state.mu.RUnlock()

	pending := make([]any, 0, len(state.Queue))
	for i := range state.Queue {
		pending = append(pending, state.Queue[i])
	}

	resp := &HistoryResponse{
		Messages:       make([]HistoryMessage, 0, len(messages)),
		Events:         make([]HistoryEvent, 0, len(events)),
		PendingQueue:   pending,
		InstanceID:     opts.InstanceID,
		Title:          state.Title,
		Workspace:      state.Workspace,
		Workdir:        state.Workdir,
		LastSeq:        state.LastSeq,
		SnapshotCutoff: opts.SnapshotCutoff,
		// Forward (since_seq) requests only: the client's watermark predates
		// the cutoff, so the journal can no longer fill that gap. Backward
		// (before_seq) requests have no "gap since I was last here" concept
		// to violate - they just walk pages, bounded by EventsHasMoreBack.
		Truncated: !opts.Backward && opts.SnapshotCutoff > 0 && opts.StartSeq < opts.SnapshotCutoff,
		Tools:     make([]map[string]any, 0, len(state.Tools)),
	}

	for i := range messages {
		m := &messages[i]
		toolCalls := make([]any, 0, len(m.ToolCallIDs))
		for _, callID := range m.ToolCallIDs {
			tc, ok := state.ToolCalls[callID]
			if !ok {
				continue
			}
			entry := map[string]any{
				"id":          tc.CallID,
				"name":        tc.Name,
				"arguments":   tc.Arguments,
				"status":      tc.Status,
				"output":      tc.Output,
				"duration_ms": tc.DurationMs,
			}
			if tc.UnifiedDiff != "" {
				entry["unified_diff"] = tc.UnifiedDiff
			}
			if tc.PreviousContent != "" {
				entry["previous_content"] = tc.PreviousContent
			}
			if tc.NewContent != "" {
				entry["new_content"] = tc.NewContent
			}
			if tc.Error != "" {
				entry["error"] = tc.Error
			}
			toolCalls = append(toolCalls, entry)
		}
		resp.Messages = append(resp.Messages, HistoryMessage{
			Role:               m.Role,
			Content:            m.Content,
			Reasoning:          m.Reasoning,
			ReasoningStartedAt: m.ReasoningStartedAt,
			ReasoningEndedAt:   m.ReasoningEndedAt,
			Seq:                m.Seq,
			StepID:             m.StepID,
			Ts:                 unixNanoToISO(m.TsUnixNano),
			ToolCalls:          toolCalls,
			Attachments:        m.Attachments,
			Parts:              m.Parts,
		})
	}

	for _, tool := range state.Tools {
		resp.Tools = append(resp.Tools, map[string]any{
			"name":        tool.Name,
			"description": tool.Description,
			"parameters":  tool.Parameters,
		})
	}

	sorted := append([]Event(nil), events...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Seq < sorted[j].Seq })

	if opts.Backward {
		// Eligible = strictly before the cursor (0 means no upper bound - the
		// "from the very end" sentinel), still in ascending order.
		eligible := sorted
		if opts.BeforeSeq > 0 {
			eligible = eligible[:0:0]
			for i := range sorted {
				if sorted[i].Seq >= opts.BeforeSeq {
					break // sorted ascending - nothing past this point qualifies
				}
				eligible = append(eligible, sorted[i])
			}
		}
		limit := opts.MaxEvents
		if limit <= 0 || limit > len(eligible) {
			limit = len(eligible)
		}
		start := len(eligible) - limit
		// The initial "from the end" page must never start mid-turn: a cut
		// inside a turn separates its own user_message (and part of its
		// reasoning/response) from the rest, which a fixed event budget
		// alone cannot guarantee once a single turn outgrows that budget.
		// Walk back to the nearest turn boundary so the page always opens
		// on a turn's own first event. Only for the true initial load
		// (BeforeSeq == 0) - a scroll-up page keeps the fixed budget.
		if opts.BeforeSeq == 0 && start > 0 {
			corrID := eligible[start].CorrelationID
			for corrID != "" && start > 0 && eligible[start-1].CorrelationID == corrID {
				start--
			}
		}
		page := eligible[start:]
		for i := range page {
			resp.Events = append(resp.Events, eventToHistoryEvent(&page[i], opts.IncludePayload))
		}
		resp.EventsHasMoreBack = start > 0
		if len(page) > 0 {
			resp.EventsPrevSeq = page[0].Seq
		}
	} else {
		startSeq := opts.StartSeq
		maxEvents := opts.MaxEvents
		if maxEvents <= 0 {
			maxEvents = len(sorted)
		}
		for i := range sorted {
			ev := &sorted[i]
			if ev.Seq <= startSeq {
				continue
			}
			if len(resp.Events) >= maxEvents {
				resp.EventsHasMore = true
				break
			}
			resp.Events = append(resp.Events, eventToHistoryEvent(ev, opts.IncludePayload))
		}
		if n := len(resp.Events); n > 0 {
			resp.EventsNextSeq = resp.Events[n-1].Seq + 1
		} else {
			resp.EventsNextSeq = startSeq
		}
	}
	resp.EventCount = len(resp.Events)
	resp.EventsTotal = len(sorted)

	return resp
}

func BuildEvents(events []Event, opts ViewOptions) *EventsResponse {
	sorted := append([]Event(nil), events...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Seq < sorted[j].Seq })
	maxN := opts.MaxEvents
	if maxN <= 0 {
		maxN = len(sorted)
	}
	out := make([]HistoryEvent, 0)
	for i := range sorted {
		ev := &sorted[i]
		if ev.Seq <= opts.StartSeq {
			continue
		}
		if len(out) >= maxN {
			break
		}
		out = append(out, eventToHistoryEvent(ev, opts.IncludePayload))
	}
	return &EventsResponse{Events: out, Count: len(out), Total: len(sorted)}
}

func eventToHistoryEvent(ev *Event, includePayload bool) HistoryEvent {
	hev := HistoryEvent{
		ID:            fmt.Sprintf("%s:%d", ev.SessionID, ev.Seq),
		Ts:            unixNanoToISO(ev.TsUnixNano),
		Seq:           ev.Seq,
		Kind:          envelopeKindFor(ev.Type),
		Type:          string(ev.Type),
		CorrelationID: ev.CorrelationID,
		StepID:        ev.StepID,
	}
	if includePayload {
		hev.Payload = eventPayload(ev)
	}
	return hev
}

func eventPayload(ev *Event) any {
	switch {
	case ev.Message != nil:
		return ev.Message
	case ev.Tool != nil:
		return ev.Tool
	case ev.Approval != nil:
		return ev.Approval
	case ev.Notification != nil:
		return ev.Notification
	case ev.Flow != nil:
		return ev.Flow
	case ev.Memory != nil:
		return ev.Memory
	case ev.Workspace != nil:
		return ev.Workspace
	case ev.Agent != nil:
		return ev.Agent
	case ev.Widget != nil:
		return ev.Widget
	case ev.Preview != nil:
		return ev.Preview
	case ev.Todo != nil:
		return ev.Todo
	case ev.Cost != nil:
		return ev.Cost
	case ev.Compact != nil:
		return ev.Compact
	case ev.CtxTokens != nil:
		return ev.CtxTokens
	case ev.CtxCompact != nil:
		return ev.CtxCompact
	case ev.Meta != nil:
		return ev.Meta
	case ev.Error != nil:
		return ev.Error
	case ev.Retry != nil:
		return ev.Retry
	case ev.Turn != nil:
		return ev.Turn
	case ev.Background != nil:
		return ev.Background
	case ev.WorkspaceChanges != nil:
		return ev.WorkspaceChanges
	case ev.Hook != nil:
		return ev.Hook
	case ev.Queue != nil:
		return ev.Queue
	}
	return nil
}

func envelopeKindFor(t EventType) string {
	switch t {
	case EventError, EventQuarantine:
		return "error"
	case EventSessionStarted, EventSessionEnded, EventSessionInterrupt, EventCompactDone:
		return "system"
	}
	return "session"
}

func isControlEvent(t EventType) bool {
	switch t {
	case EventSessionStarted, EventSessionEnded, EventSessionInterrupt, EventCompactDone, EventQuarantine:
		return true
	}
	return false
}

func unixNanoToISO(ns int64) string {
	if ns == 0 {
		return ""
	}
	return time.Unix(0, ns).UTC().Format(time.RFC3339Nano)
}

func SocketRoomsFor(ev *Event) []string {
	out := make([]string, 0, 3)
	if ev.SessionID != "" {
		out = append(out, "session:"+ev.SessionID)
	}
	if ev.AppID != "" {
		out = append(out, "app:"+ev.AppID)
	}
	if ev.UserID != "" {
		out = append(out, "user:"+ev.UserID)
	}
	return out
}

func PrimaryRoomFor(ev *Event) string {
	if ev.SessionID != "" {
		return "session:" + ev.SessionID
	}
	if ev.AppID != "" {
		return "app:" + ev.AppID
	}
	if ev.UserID != "" {
		return "user:" + ev.UserID
	}
	return ""
}

const SubAgentSep = "::agent::"

func SubAgentSession(sid string) (root, runID string, isSub bool) {
	first := strings.Index(sid, SubAgentSep)
	if first < 0 {
		return "", "", false
	}
	last := strings.LastIndex(sid, SubAgentSep)
	root = sid[:first]
	runID = sid[last+len(SubAgentSep):]
	if root == "" || runID == "" {
		return "", "", false
	}
	return root, runID, true
}

func SubAgentAncestors(sid string) []string {
	if !strings.Contains(sid, SubAgentSep) {
		return nil
	}
	parts := strings.Split(sid, SubAgentSep)
	out := make([]string, 0, len(parts)-1)
	cur := parts[0]
	out = append(out, cur)
	for i := 1; i < len(parts)-1; i++ {
		cur = cur + SubAgentSep + parts[i]
		out = append(out, cur)
	}
	return out
}

func generateInstanceID() string {
	return fmt.Sprintf("inst-%d", time.Now().UnixNano())
}

func BuildEnvelope(ev *Event) SocketEnvelope {
	return (&EnvelopeBuilder{InstanceID: generateInstanceID()}).Build(ev)
}
