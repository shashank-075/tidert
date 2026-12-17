package runtime

import (
	"context"
	"log/slog"

	"github.com/tidert/tidert/runtime/pkg/harness/contextcompact"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

const maxRefusals = 3

// refused prepares the next request after the provider found one too long. The first time, the session is compacted with
// the strategy of the app. If the provider refuses again, the room given to the request and to its answer is halved each
// time, so a conversation that cannot be compacted still gets an answer.
func (e *Engine) refused(ctx context.Context, in TurnInput, agent *schema.Agent, snap *sessionstore.SessionSnapshot, pp preparedPrompt, req *llm.ChatRequest, cause error, refusals int, usingFallback bool, pol autoCompactPolicy) {
	stated, room := contextcompact.WindowFromOverflow(cause), 0
	if usingFallback && stated > 0 {
		stated, room = 0, promptCeiling(stated, agent.Brain)
	}
	if refusals > 1 {
		room = smallestKnown(room, max(pp.measure.total()/2, 1))
		if req.MaxTokens != nil {
			half := max(*req.MaxTokens/2, 1)
			req.MaxTokens = &half
		}
	}
	if stated > 0 && e.resolvedModelWindow(*snap, agent.Brain) <= 0 {
		e.learnModelWindow(ctx, in, agent, req.Model, stated)
	}
	pp.ledger.refuse(stated, room, pp.measure, pp.window, contextcompact.RequestedFromOverflow(cause))
	e.Logger.Warn("runtime: the provider refused the request as too long",
		slog.String("session_id", in.SessionID), slog.String("model", req.Model), slog.Int("refusals", refusals),
		slog.Int("measured", pp.measure.total()), slog.Int("stated_window", stated), slog.String("cause", cause.Error()))
	if refusals == 1 && e.Compactor != nil {
		keep := 0
		if agent.Brain.Context != nil {
			keep = agent.Brain.Context.KeepRecent
		}
		PingTurnKeepalive(ctx)
		cctx := contextcompact.WithCause(ctx, contextcompact.Cause{Reason: contextcompact.CauseProviderRefused,
			Measured: pp.measure.total(), Limit: promptCeiling(pp.ledger.window(pp.window), agent.Brain), Provider: contextcompact.RequestedFromOverflow(cause)})
		if err := e.Compactor.CompactSession(cctx, in.SessionID, pol.strategy, contextcompact.EmergencyKeepRecent(keep)); err != nil {
			e.Logger.Warn("runtime: compacting after a refusal failed; the request is fitted instead",
				slog.String("session_id", in.SessionID), slog.String("err", err.Error()))
		}
		PingTurnKeepalive(ctx)
	}
	if e.Sessions != nil {
		if st, err := e.Sessions.State(in.SessionID); err == nil && st != nil {
			*snap = st.Snapshot()
		}
	}
}
