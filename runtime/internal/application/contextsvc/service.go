package contextsvc

import (
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

const DefaultOutputReserved = 4096

// DefaultCompactionThreshold is the fraction of the window at which auto
// compaction fires when the app declares none.
const DefaultCompactionThreshold = 0.95

// The headroom left above the default compaction point: a tenth of the limit, at least compactionMinBuffer tokens, at
// most compactionAbsBuffer and never more than a quarter of the limit. The count is exact: the headroom only has to
// hold what a turn adds before the next measure.
const (
	compactionAbsBuffer     = 13000
	compactionMinBuffer     = 2000
	compactionBufferFrac    = 0.10
	compactionMaxBufferFrac = 0.25
)

// CompactionTriggerPoint is where compaction actually fires: the ratio point,
// or, with the default ratio, a fixed headroom off the ceiling when that comes
// first. A ratio an app declares is its own choice and is kept as it is. One
// implementation, because a client that recomputes it drifts the day it moves.
func CompactionTriggerPoint(limit int, threshold float64) int {
	if limit <= 0 || threshold <= 0 {
		return 0
	}
	ratioPoint := int(float64(limit) * threshold)
	if threshold != DefaultCompactionThreshold {
		return ratioPoint
	}
	buffer := min(max(int(float64(limit)*compactionBufferFrac), compactionMinBuffer), compactionAbsBuffer, int(float64(limit)*compactionMaxBufferFrac))
	if bufferPoint := limit - buffer; bufferPoint < ratioPoint {
		return bufferPoint
	}
	return ratioPoint
}

type Snapshot struct {
	TokensUsed         int     `json:"tokens_used"`
	MaxTokens          int     `json:"max_tokens"`
	Window             int     `json:"window"`
	OutputReserved     int     `json:"output_reserved"`
	Pressure           float64 `json:"pressure"`
	Remaining          int     `json:"remaining"`
	HasAnchor          bool    `json:"has_anchor"`
	CutoffSeq          uint64  `json:"cutoff_seq,omitempty"`
	Strategy           string  `json:"strategy,omitempty"`
	CompactionInflight bool    `json:"compaction_inflight,omitempty"`
	// WindowKnown is false when a model id is set but no authoritative
	// window could be resolved (gateway / session / yaml). Callers must
	// NOT treat Window==0 as DefaultContextWindow in that case.
	WindowKnown bool `json:"window_known"`
}

// PickWindow is the context a turn may fill, the one place it is decided.
//
// The model's window comes from the gateway first (it holds each model's real window now, so it wins over a session's frozen
// EntryModelWindow, which can be stale), else from that EntryModelWindow (models the gateway does not know: BYOK, local).
// A max_tokens the agent (brain.context) or the app (runtime.context) declares is the app's own budget: it caps the model's
// window, it never lifts it. With neither: a known model is 0 (unknown, never invent a window), an empty model is
// DefaultContextWindow (legacy and anonymous paths only).
func PickWindow(model string, entry, gateway, brainMax, runtimeMax int) int {
	window := firstPositive(gateway, entry)
	budget := firstPositive(brainMax, runtimeMax)
	switch {
	case window > 0 && budget > 0:
		return min(window, budget)
	case window > 0:
		return window
	case budget > 0:
		return budget
	}
	if strings.TrimSpace(model) != "" {
		return 0
	}
	return contextcompact.DefaultContextWindow
}

func Resolve(snap sessionstore.SessionSnapshot, brain schema.Brain) Snapshot {
	return ResolveWithRuntime(snap, brain, 0)
}

func ResolveWithRuntime(snap sessionstore.SessionSnapshot, brain schema.Brain, runtimeMaxTokens int) Snapshot {
	return ResolveWithRuntimeAndGateway(snap, brain, runtimeMaxTokens, 0)
}

func ResolveWithRuntimeAndGateway(snap sessionstore.SessionSnapshot, brain schema.Brain, runtimeMaxTokens, gatewayWindow int) Snapshot {
	reserved := 0
	brainMax := 0
	if brain.Context != nil {
		reserved = brain.Context.OutputReserved
		brainMax = brain.Context.MaxTokens
	}
	window := PickWindow(brain.Model, snap.EntryModelWindow, gatewayWindow, brainMax, runtimeMaxTokens)
	known := window > 0 || strings.TrimSpace(brain.Model) == ""
	if reserved <= 0 {
		reserved = DefaultOutputReserved
	}
	maxTok := window
	if maxTok > reserved {
		maxTok -= reserved
	}
	if window <= 0 {
		maxTok = 0
	}

	used := snap.ContextTokens
	if snap.ContextProviderTokens > used {
		used = snap.ContextProviderTokens
	}
	s := Snapshot{
		TokensUsed:         used,
		MaxTokens:          maxTok,
		Window:             window,
		OutputReserved:     reserved,
		HasAnchor:          used > 0,
		CompactionInflight: snap.CompactionInflight,
		WindowKnown:        known,
	}
	if snap.ContextCompaction != nil {
		s.CutoffSeq = snap.ContextCompaction.CutoffSeq
		s.Strategy = snap.ContextCompaction.Strategy
	}
	if maxTok > 0 {
		s.Pressure = float64(used) / float64(maxTok)
		if r := maxTok - used; r > 0 {
			s.Remaining = r
		}
	}
	return s
}

func firstPositive(vs ...int) int {
	for _, v := range vs {
		if v > 0 {
			return v
		}
	}
	return 0
}
