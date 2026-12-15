package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/tidert/tidert/runtime/pkg/harness/adapter"
	"github.com/tidert/tidert/runtime/pkg/harness/contextsvc"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type preparedPrompt struct {
	msgs    []llm.ChatMessage
	ledger  *promptLedger
	measure promptMeasure
	window  int
}

// toolsPiece measures the tools a request offers, one piece each: a tool found by a search adds its own size, and the
// tools already sent keep their known cost.
type toolsPiece struct {
	first  *llm.ToolSpec
	n      int
	pieces []promptPiece
}

func (t *toolsPiece) of(tools []llm.ToolSpec) []promptPiece {
	if len(tools) == 0 {
		return nil
	}
	if t.first == &tools[0] && t.n == len(tools) {
		return t.pieces
	}
	pieces := make([]promptPiece, 0, len(tools))
	var b strings.Builder
	for i := range tools {
		b.Reset()
		b.WriteString(tools[i].Name)
		b.WriteByte('\n')
		b.WriteString(tools[i].Description)
		b.WriteByte('\n')
		if raw, err := json.Marshal(tools[i].Parameters); err == nil {
			b.Write(raw)
		}
		b.WriteByte('\n')
		pieces = append(pieces, textPiece(b.String()))
	}
	t.first, t.n, t.pieces = &tools[0], len(tools), pieces
	return pieces
}

type promptInput struct {
	conv         *adapter.Converter
	systemPrompt string
	tools        []llm.ToolSpec
	toolsMemo    *toolsPiece
	guard        bool
	pol          autoCompactPolicy
	keep         *int
	pressure     *int
}

func (e *Engine) preparePrompt(ctx context.Context, in TurnInput, agent *schema.Agent, snap *sessionstore.SessionSnapshot, pi promptInput) (preparedPrompt, error) {
	brain := agent.Brain
	l := e.ledger(in.SessionID, brain.Model)
	var fixed []promptPiece
	if pi.systemPrompt != "" {
		fixed = append(fixed, textPiece(pi.systemPrompt))
	}
	if pi.toolsMemo != nil {
		fixed = append(fixed, pi.toolsMemo.of(pi.tools)...)
	}

	view := e.storedRecalls(snap, e.viewMessages(*snap, brain, *pi.pressure))
	l.seed(*snap, view)
	m := l.measure(fixed, view)
	if pi.guard && e.guardContextPressure(ctx, in, agent, snap, pi.pol, pi.keep, pi.pressure, m.total()) {
		view = e.storedRecalls(snap, e.viewMessages(*snap, brain, *pi.pressure))
		m = l.measure(fixed, view)
	}

	window := e.resolvedModelWindow(*snap, brain)
	ceiling := promptCeiling(window, brain)
	if ceiling > 0 && m.total() > ceiling && !m.exact() && e.PromptCounter != nil {
		if err := e.countPieces(ctx, in.SessionID, brain.Provider, brain.Model, l, m.missing); err != nil {
			e.Logger.Warn("runtime: exact count before a near-ceiling call failed; the proven bound is kept",
				slog.String("session_id", in.SessionID), slog.String("err", err.Error()))
		}
		m = l.measure(fixed, view)
	}
	fitCeiling := ceiling
	if e.Recall != nil && ceiling > 0 {
		fitCeiling = ceiling - e.recallRoom(ceiling, 0)
	}
	if ceiling > 0 && m.total() > fitCeiling {
		before := m.total()
		fixedCost := 0
		for _, p := range fixed {
			fixedCost += l.costOf(p)
		}
		fr := fitView(view, l.costs(view), m.total()-fitCeiling, m.frame)
		view = fr.msgs
		m = l.measure(fixed, view)
		e.Logger.Warn("runtime: the request was above the model's context limit and was fitted",
			slog.String("session_id", in.SessionID), slog.Int("tokens_before", before),
			slog.Int("tokens_after", m.total()), slog.Int("limit", ceiling),
			slog.Int("out_of_view", fr.dropped), slog.Int("shortened", fr.snipped),
			slog.Int("system_and_tools", fixedCost))
		if m.total() > ceiling {
			return preparedPrompt{}, fmt.Errorf("runtime: the request needs %d tokens and the model accepts %d; the system prompt and tools alone take %d", m.total(), ceiling, fixedCost)
		}
	}
	if e.Recall != nil {
		if v, n := e.newRecall(ctx, in, snap, view, e.recallRoom(ceiling, m.total())); n > 0 {
			view = v
			m = l.measure(fixed, view)
		}
	}
	if !m.exact() {
		e.countLater(in.SessionID, brain.Provider, brain.Model, l, m.missing)
	}
	return preparedPrompt{
		msgs:    e.convertView(ctx, pi.conv, *snap, pi.systemPrompt, in.SessionID, brain, view),
		ledger:  l,
		measure: m,
		window:  window,
	}, nil
}

func (e *Engine) recallRoom(ceiling, used int) int {
	room := e.RecallMaxBytes
	if ceiling > 0 {
		if share := int(float64(ceiling) * e.RecallShare); e.RecallShare > 0 && (room <= 0 || share < room) {
			room = share
		}
		if left := ceiling - used; left < room {
			room = left
		}
	}
	return room
}

func promptCeiling(window int, brain schema.Brain) int {
	if window <= 0 {
		return 0
	}
	reserved := contextsvc.DefaultOutputReserved
	if brain.Context != nil && brain.Context.OutputReserved > 0 {
		reserved = brain.Context.OutputReserved
	}
	if window <= reserved {
		return window
	}
	return window - reserved
}

func (l *promptLedger) costOf(p promptPiece) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n, ok := l.lookup(p.key); ok {
		return n
	}
	return len(p.text())
}

func (pp preparedPrompt) clampOutput(req *llm.ChatRequest) {
	if pp.window <= 0 || req.MaxTokens == nil {
		return
	}
	room := pp.window - pp.measure.total()
	if room > 0 && *req.MaxTokens > room {
		v := room
		req.MaxTokens = &v
	}
}
