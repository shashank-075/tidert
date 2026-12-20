package evals

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/tidert/tidert/gateway/internal/datasets"
)

// Estimate methods.
const (
	ByModelPrices  = "model_prices"
	ByOriginalRate = "original_rate"
	ByOriginalCost = "original_cost"
	Unpriced       = "unpriced"
)

// CaseEstimate prices the replay of one case.
type CaseEstimate struct {
	CaseID      int64   `json:"case_id"`
	Title       string  `json:"title"`
	SessionID   string  `json:"session_id"`
	FromMessage int     `json:"from_message"`
	Messages    int     `json:"messages"`
	OfMessages  int     `json:"of_messages"`
	TokensIn    int64   `json:"tokens_in"`
	TokensOut   int64   `json:"tokens_out"`
	USD         float64 `json:"usd"`
	Method      string  `json:"method"`
}

// Estimation prices a run before it starts.
type Estimation struct {
	Cases    []CaseEstimate `json:"cases"`
	TotalUSD float64        `json:"total_usd"`
	Unpriced int            `json:"unpriced"`
}

// Estimate prices the replay of count messages of every case of a dataset,
// from its from-th message (0 = all that follow). With a model whose prices the gateway knows, it
// is the original's tokens at that model's list prices, without cache
// discounts; else it is the original's tokens at the cost per token the
// gateway measured for the original; else what the gateway measured for the
// frozen turns.
func (s *Store) Estimate(ctx context.Context, dataset int64, model string, from, messages int) (Estimation, error) {
	from = max(from, 1)
	if _, err := s.datasets.Dataset(ctx, dataset); err != nil {
		if errors.Is(err, datasets.ErrNotFound) {
			return Estimation{}, ErrNotFound
		}
		return Estimation{}, err
	}
	var inPrice, outPrice float64
	if model != "" {
		err := s.pool.QueryRow(ctx, `SELECT COALESCE(cost_per_1k_input_tokens, 0)::float8, COALESCE(cost_per_1k_output_tokens, 0)::float8 FROM gateway_models WHERE alias = $1 AND archived_at IS NULL`, model).Scan(&inPrice, &outPrice)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return Estimation{}, err
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT id, title, session_id FROM gateway_dataset_cases WHERE dataset_id = $1 ORDER BY id`, dataset)
	if err != nil {
		return Estimation{}, err
	}
	var cases []CaseEstimate
	for rows.Next() {
		var c CaseEstimate
		if err := rows.Scan(&c.CaseID, &c.Title, &c.SessionID); err != nil {
			rows.Close()
			return Estimation{}, err
		}
		cases = append(cases, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Estimation{}, err
	}
	out := Estimation{Cases: []CaseEstimate{}}
	for _, c := range cases {
		all, err := s.originalMessages(ctx, dataset, c.CaseID)
		if err != nil {
			return Estimation{}, err
		}
		picked := window(all, from, messages)
		c.FromMessage, c.Messages, c.OfMessages = from, len(picked), len(all)
		viewCost := 0.0
		for _, m := range picked {
			c.TokensIn += m.TokensIn
			c.TokensOut += m.TokensOut
			viewCost += m.CostUSD
		}
		switch {
		case inPrice+outPrice > 0 && c.TokensIn+c.TokensOut > 0:
			c.USD, c.Method = (float64(c.TokensIn)*inPrice+float64(c.TokensOut)*outPrice)/1000, ByModelPrices
		case c.TokensIn > 0:
			rate, err := s.originalRate(ctx, c.SessionID)
			if err != nil {
				return Estimation{}, err
			}
			if rate > 0 {
				c.USD, c.Method = float64(c.TokensIn+c.TokensOut)*rate, ByOriginalRate
			} else {
				c.Method = Unpriced
			}
		case viewCost > 0:
			c.USD, c.Method = viewCost, ByOriginalCost
		default:
			c.Method = Unpriced
		}
		if c.Method == Unpriced {
			out.Unpriced++
		}
		out.TotalUSD += c.USD
		out.Cases = append(out.Cases, c)
	}
	return out, nil
}

// originalRate is what a token of the original conversation cost, as the
// gateway measured it, or 0 when it measured nothing.
func (s *Store) originalRate(ctx context.Context, session string) (float64, error) {
	var cost float64
	var tokens int64
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(SUM(total_cost_usd), 0)::float8, COALESCE(SUM(prompt_tokens + completion_tokens), 0) FROM gateway_usage_events WHERE external_sid = $1 OR external_sid LIKE $2 ESCAPE '\'`,
		session, subSessions(session)).Scan(&cost, &tokens)
	if err != nil || tokens == 0 {
		return 0, err
	}
	return cost / float64(tokens), nil
}

func (s *Store) originalMessages(ctx context.Context, dataset, caseID int64) ([]Message, error) {
	events, err := s.datasets.Events(ctx, dataset, caseID)
	if err != nil {
		return nil, err
	}
	if events != nil {
		return runtimeMessages(events), nil
	}
	_, view, err := s.datasets.Case(ctx, dataset, caseID)
	if err != nil {
		return nil, err
	}
	return viewMessages(view), nil
}
