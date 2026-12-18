package runtime

import (
	"github.com/tidert/tidert/runtime/pkg/harness"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

func (l *promptLedger) remember(fixed []promptPiece, system int, brain schema.Brain) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fixed, l.system, l.brain, l.ready = fixed, system, brain, true
}

// rememberParts prepares the measure of a session no request was made for yet: after a restart, the system prompt and
// the tools of its agent are known before its first turn.
func (e *Engine) rememberParts(sessionID string, brain schema.Brain, systemPrompt string, tools []llm.ToolSpec) {
	if brain.Model == "" {
		return
	}
	var fixed []promptPiece
	if systemPrompt != "" {
		fixed = append(fixed, textPiece(systemPrompt))
	}
	system := len(fixed)
	fixed = append(fixed, (&toolsPiece{}).of(tools)...)
	l := e.ledger(sessionID, brain.Model)
	l.mu.Lock()
	ready := l.ready
	l.mu.Unlock()
	if !ready {
		l.remember(fixed, system, brain)
	}
}

// MeasureContext measures the request the session's next call would send: the same view, the same pieces and the same
// counts as the call itself, without the message that will start it.
func (e *Engine) MeasureContext(sessionID, model string) (harness.ContextMeasure, bool) {
	l, ok := e.promptLedgers.load(sessionID)
	if !ok || e.Sessions == nil {
		return harness.ContextMeasure{}, false
	}
	l.mu.Lock()
	fixed, system, brain, ready, same := l.fixed, l.system, l.brain, l.ready, l.model == model
	l.mu.Unlock()
	if !ready || !same || model == "" {
		return harness.ContextMeasure{}, false
	}
	st, err := e.Sessions.State(sessionID)
	if err != nil || st == nil {
		return harness.ContextMeasure{}, false
	}
	snap := st.Snapshot()
	view := e.storedRecalls(&snap, e.viewMessages(snap, brain, 0))
	m := l.measure(fixed, view)
	out := harness.ContextMeasure{Total: m.total(), Exact: m.exact()}
	for i, p := range fixed {
		if i < system {
			out.System += l.costOf(p)
		} else {
			out.Tools += l.costOf(p)
		}
	}
	out.Messages = max(out.Total-out.System-out.Tools, 0)
	out.Parts = e.partsOf(sessionID, l, fixed, system, view, snap.Recalls, m)
	return out, true
}
