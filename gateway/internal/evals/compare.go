package evals

import (
	"context"
	"sort"
	"time"
)

// Usage is what the model calls of one message consumed.
type Usage struct {
	Measured      bool    `json:"measured"`
	Estimated     bool    `json:"estimated,omitempty"`
	Calls         int     `json:"calls"`
	TokensIn      int64   `json:"tokens_in"`
	TokensOut     int64   `json:"tokens_out"`
	CacheRead     int64   `json:"cache_read_tokens"`
	CostUSD       float64 `json:"cost_usd"`
	CompactionUSD float64 `json:"compaction_usd"`
}

func (u *Usage) add(o Usage) {
	u.Measured = u.Measured || o.Measured
	u.Estimated = u.Estimated || o.Estimated
	u.Calls += o.Calls
	u.TokensIn += o.TokensIn
	u.TokensOut += o.TokensOut
	u.CacheRead += o.CacheRead
	u.CostUSD += o.CostUSD
	u.CompactionUSD += o.CompactionUSD
}

// MessageComparison sets a message's replay beside its original.
type MessageComparison struct {
	N        int       `json:"n"`
	At       time.Time `json:"at"`
	Original Usage     `json:"original"`
	Replay   *Usage    `json:"replay,omitempty"`
}

// Comparison sets a case's replay beside its original, message by message.
// The original's cost and calls are what the gateway measured. For messages
// whose calls did not go through the gateway, the tokens come from the
// recording and the cost is estimated at the cost per token the gateway
// measured for the rest of the conversation (Estimated).
type Comparison struct {
	Result   Result              `json:"result"`
	Messages []MessageComparison `json:"messages"`
	Original Usage               `json:"original"`
	Replay   Usage               `json:"replay"`
	Compared int                 `json:"compared_messages"`
}

type usageEvent struct {
	at   int64
	role string
	u    Usage
}

func (s *Store) usageOf(ctx context.Context, session string) ([]usageEvent, error) {
	rows, err := s.pool.Query(ctx, `SELECT created_at, COALESCE(agent_role, ''), prompt_tokens, completion_tokens, COALESCE(cache_read_tokens, 0), COALESCE(total_cost_usd, 0)::float8
		FROM gateway_usage_events WHERE external_sid = $1 OR external_sid LIKE $2 ESCAPE '\' ORDER BY created_at`, session, subSessions(session))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageEvent
	for rows.Next() {
		var at time.Time
		var e usageEvent
		if err := rows.Scan(&at, &e.role, &e.u.TokensIn, &e.u.TokensOut, &e.u.CacheRead, &e.u.CostUSD); err != nil {
			return nil, err
		}
		e.at, e.u.Calls, e.u.Measured = at.UnixNano(), 1, true
		if e.role == "compaction" {
			e.u.CompactionUSD = e.u.CostUSD
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// bucket sums the events of each message: from its start to the next one's.
func bucket(events []usageEvent, starts []int64, until int64) []Usage {
	out := make([]Usage, len(starts))
	for _, e := range events {
		i := sort.Search(len(starts), func(i int) bool { return starts[i] > e.at }) - 1
		if i < 0 || (until > 0 && e.at >= until) {
			continue
		}
		out[i].add(e.u)
	}
	return out
}

// Compare sets a case's replay beside its original.
func (s *Store) Compare(ctx context.Context, run, caseID int64) (Comparison, error) {
	r, results, err := s.Get(ctx, run)
	if err != nil {
		return Comparison{}, err
	}
	var res *Result
	for i := range results {
		if results[i].CaseID == caseID {
			res = &results[i]
		}
	}
	if res == nil {
		return Comparison{}, ErrNotFound
	}
	all, err := s.originalMessages(ctx, r.DatasetID, caseID)
	if err != nil {
		return Comparison{}, err
	}
	picked := firstMessages(all, r.Messages)
	out := Comparison{Result: *res, Messages: []MessageComparison{}}
	starts := make([]int64, len(picked))
	for i, m := range picked {
		starts[i] = m.AtNs
	}
	until := int64(0)
	if len(picked) < len(all) {
		until = all[len(picked)].AtNs
	}
	orig, err := s.usageOf(ctx, res.SourceSessionID)
	if err != nil {
		return Comparison{}, err
	}
	origUsage := bucket(orig, starts, until)
	rate, err := s.originalRate(ctx, res.SourceSessionID)
	if err != nil {
		return Comparison{}, err
	}
	var replayUsage []Usage
	if res.ReplaySessionID != "" && len(res.MessageStarts) > 0 {
		ev, err := s.usageOf(ctx, res.ReplaySessionID)
		if err != nil {
			return Comparison{}, err
		}
		replayUsage = bucket(ev, res.MessageStarts, 0)
	}
	for i, m := range picked {
		o := origUsage[i]
		if !o.Measured {
			o.TokensIn, o.TokensOut = m.TokensIn, m.TokensOut
			o.CostUSD = m.CostUSD
			if o.CostUSD == 0 && rate > 0 {
				o.CostUSD, o.Estimated = float64(m.TokensIn+m.TokensOut)*rate, true
			}
		}
		mc := MessageComparison{N: i + 1, At: time.Unix(0, m.AtNs).UTC(), Original: o}
		if i < len(replayUsage) {
			rep := replayUsage[i]
			mc.Replay = &rep
			out.Compared++
			out.Original.add(o)
			out.Replay.add(rep)
		}
		out.Messages = append(out.Messages, mc)
	}
	return out, nil
}
