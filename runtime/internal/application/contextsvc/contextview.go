package contextsvc

import (
	"sync"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

type ContextView struct {
	Used           int     `json:"used"`
	Window         int     `json:"window"`
	Limit          int     `json:"limit"`
	OutputReserved int     `json:"output_reserved"`
	Remaining      int     `json:"remaining"`
	Pressure       float64 `json:"pressure"`
	PressurePct    int     `json:"pressure_pct"`
	HasAnchor      bool    `json:"has_anchor"`

	System      int `json:"system"`
	Tools       int `json:"tools"`
	Messages    int `json:"messages"`
	SystemPct   int `json:"system_pct"`
	ToolsPct    int `json:"tools_pct"`
	MessagesPct int `json:"messages_pct"`

	Compacting      bool   `json:"compacting"`
	Compacted       bool   `json:"compacted"`
	Compactions     int    `json:"compactions"`
	CutoffSeq       uint64 `json:"cutoff_seq"`
	Strategy        string `json:"strategy"`
	MessagesDropped int    `json:"messages_dropped"`

	Turns        int `json:"turns"`
	MessageCount int `json:"message_count"`
	ToolCalls    int `json:"tool_calls"`
	Round        int `json:"round"`

	TokensIn  int64   `json:"tokens_in"`
	TokensOut int64   `json:"tokens_out"`
	CostUSD   float64 `json:"cost_usd"`

	Provider   string `json:"provider"`
	Model      string `json:"model"`
	Exact      bool   `json:"exact"`
	Source     string `json:"source"`
	UpdatedSeq uint64 `json:"updated_seq"`

	LiveOutput int `json:"live_output"`

	// Breakdown is what the context is made of, with every tool's own weight. Absent until the engine has measured a
	// request for the session.
	Breakdown *Breakdown `json:"breakdown,omitempty"`

	// WindowKnown mirrors Snapshot.WindowKnown — false means do not
	// trigger ratio-based compaction against a fabricated limit.
	WindowKnown bool `json:"window_known"`
}

func ViewFromSnapshot(snap sessionstore.SessionSnapshot, brain schema.Brain) ContextView {
	return ViewFromSnapshotWithRuntime(snap, brain, 0)
}

func ViewFromSnapshotWithRuntime(snap sessionstore.SessionSnapshot, brain schema.Brain, runtimeMaxTokens int) ContextView {
	return ViewFromSnapshotWithRuntimeAndGateway(snap, brain, runtimeMaxTokens, 0)
}

func ViewFromSnapshotWithRuntimeAndGateway(snap sessionstore.SessionSnapshot, brain schema.Brain, runtimeMaxTokens, gatewayWindow int) ContextView {
	s := ResolveWithRuntimeAndGateway(snap, brain, runtimeMaxTokens, gatewayWindow)
	v := ContextView{
		Used:           s.TokensUsed,
		Window:         s.Window,
		Limit:          s.MaxTokens,
		OutputReserved: s.OutputReserved,
		Remaining:      s.Remaining,
		Pressure:       s.Pressure,
		HasAnchor:      s.HasAnchor,
		System:         snap.ContextSystemTokens,
		Tools:          snap.ContextToolsTokens,
		Messages:       snap.ContextMessageTokens,
		Compacting:     s.CompactionInflight,
		Compactions:    len(snap.Compactions),
		CutoffSeq:      s.CutoffSeq,
		Strategy:       s.Strategy,
		Turns:          snap.TurnCount,
		MessageCount:   len(snap.Messages),
		ToolCalls:      len(snap.ToolCalls),
		TokensIn:       snap.TokensIn,
		TokensOut:      snap.TokensOut,
		CostUSD:        snap.UsdTotal,
		Provider:       brain.Provider,
		Model:          brain.Model,
		Exact:          s.HasAnchor,
		Source:         "anchor",
		UpdatedSeq:     snap.LastSeq,
		WindowKnown:    s.WindowKnown,
	}
	v.Compacted = s.CutoffSeq > 0
	if v.Compacted {
		for i := range snap.Messages {
			if snap.Messages[i].Seq <= s.CutoffSeq {
				v.MessagesDropped++
			}
		}
	}
	v.derive()
	return v
}

func (v *ContextView) derive() {
	v.PressurePct = int(v.Pressure * 100)
	if v.Used > 0 {
		v.SystemPct = v.System * 100 / v.Used
		v.ToolsPct = v.Tools * 100 / v.Used
		v.MessagesPct = v.Messages * 100 / v.Used
	} else {
		v.SystemPct, v.ToolsPct, v.MessagesPct = 0, 0, 0
	}
	if v.Limit > 0 {
		if r := v.Limit - v.Used; r > 0 {
			v.Remaining = r
		} else {
			v.Remaining = 0
		}
		v.Pressure = float64(v.Used) / float64(v.Limit)
		v.PressurePct = int(v.Pressure * 100)
	}
}

func (v ContextView) WithExactTotal(total, system, tools, messages int) ContextView {
	v.Used, v.System, v.Tools, v.Messages = total, system, tools, messages
	v.HasAnchor = total > 0
	v.Exact = true
	v.Source = "tokenizer"
	v.derive()
	return v
}

// Breakdown is a context's parts, and the weight of each tool the request offers, heaviest first.
type Breakdown struct {
	sessionstore.ContextBreakdown
	ToolList []ToolTokens `json:"tool_list,omitempty"`
}

type ToolTokens struct {
	Name   string `json:"name"`
	Tokens int    `json:"tokens"`
}

// WithBreakdown is the view with what its context is made of.
func (v ContextView) WithBreakdown(b *Breakdown) ContextView {
	v.Breakdown = b
	return v
}

type Tracker struct {
	views sync.Map
}

func NewTracker() *Tracker { return &Tracker{} }

func (t *Tracker) Put(sessionID string, v ContextView) {
	if t == nil || sessionID == "" {
		return
	}
	t.views.Store(sessionID, v)
}

func (t *Tracker) Get(sessionID string) (ContextView, bool) {
	if t == nil || sessionID == "" {
		return ContextView{}, false
	}
	v, ok := t.views.Load(sessionID)
	if !ok {
		return ContextView{}, false
	}
	return v.(ContextView), true
}

func (t *Tracker) Delete(sessionID string) {
	if t == nil || sessionID == "" {
		return
	}
	t.views.Delete(sessionID)
}
