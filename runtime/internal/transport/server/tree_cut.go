package server

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/summarytree"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
)

func treePiece(n sessionstore.TreeNode) string {
	return fmt.Sprintf("[messages seq %d to %d] %s", n.FromSeq, n.ToSeq, strings.TrimSpace(n.Text))
}

func (b *treeBuilder) cut(snap *sessionstore.SessionSnapshot, wantUpTo uint64, budget int, model string) (contextcompact.Result, bool) {
	if b == nil || wantUpTo == 0 || budget <= 0 {
		return contextcompact.Result{}, false
	}
	members, err := b.members(snap.SessionID, snap)
	if err != nil || len(members) == 0 {
		return contextcompact.Result{}, false
	}
	shape := summarytree.Build(members, b.set.shape)
	floor := uint64(0)
	if cc := snap.ContextCompaction; cc != nil {
		floor = cc.CutoffSeq
	}
	have := latestNodes(snap.TreeNodes, treeDerivationVersion)
	cost := func(k summarytree.Key) (int, bool) {
		n, ok := have[k]
		if !ok {
			return 0, false
		}
		return tokencount.NearestCount(treePiece(n)+"\n\n", model), true
	}
	budget -= tokencount.NearestCount(contextcompact.FrameSummary(""), model)
	bounds := shape.Boundaries()
	for i := len(bounds) - 1; i >= 0; i-- {
		upTo := bounds[i]
		if upTo > wantUpTo {
			continue
		}
		if upTo < floor {
			break
		}
		pieces, ok := shape.Cut(upTo, budget, cost)
		if !ok {
			continue
		}
		parts := make([]string, len(pieces))
		for j, p := range pieces {
			parts[j] = treePiece(have[p.Span.Key()])
		}
		kept := make([]sessionstore.Message, 0, len(snap.Messages))
		dropped := 0
		for _, m := range snap.Messages {
			if m.Seq <= upTo {
				dropped++
				continue
			}
			kept = append(kept, m)
		}
		if dropped == 0 {
			return contextcompact.Result{}, false
		}
		if b.logger != nil {
			levels := map[int]int{}
			for _, p := range pieces {
				levels[p.Span.Level]++
			}
			b.logger.Info("tree: compaction uses a cut of the summary tree, no model call",
				slog.String("session_id", snap.SessionID), slog.Uint64("cutoff_seq", upTo),
				slog.Int("pieces", len(pieces)), slog.Any("pieces_per_level", levels), slog.Int("budget", budget))
		}
		return contextcompact.Result{
			Messages:  kept,
			Dropped:   dropped,
			CutoffSeq: upTo,
			Summary:   contextcompact.FrameSummary(strings.Join(parts, "\n\n")),
			Strategy:  contextcompact.StrategySummarize,
		}, true
	}
	return contextcompact.Result{}, false
}

func (d *Daemon) treeSummarize(ctx context.Context, sid, jwt, system, user string, maxTokens int) (string, string, error) {
	state, err := d.sessionStore.State(sid)
	if err != nil || state == nil {
		return "", "", fmt.Errorf("tree: no session %s", sid)
	}
	snap := state.Snapshot()
	c := d.compactor
	cfg, brain, agentID, byok := c.resolveContextConfig(ctx, snap.AppID, sid)
	s := &llmSummarizer{client: c.llm, brain: brain, appID: snap.AppID, sessionID: sid, agentID: agentID, byok: byok, userJWT: jwt,
		logger: c.logger, resolver: c.credResolver, secrets: c.appSecrets, userID: snap.UserID,
		customer: c.customerOf != nil && c.customerOf(ctx, sid) != "", window: c.windowOf(brain, cfg, snap)}
	text, err := s.completeFitting(ctx, system, user, maxTokens)
	return text, brain.Model, err
}
