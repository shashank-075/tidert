package db

import (
	"context"
	"time"
)

type QuotaCounter struct {
	UserID    string
	Metric    string
	WindowKey string
	Value     float64
	ResetAt   time.Time
}

type QuotaRepo struct {
	pool *Pool
}

func NewQuotaRepo(pool *Pool) *QuotaRepo { return &QuotaRepo{pool: pool} }

const upsertQuotaSQL = `
INSERT INTO gateway_quota_counters (user_id, metric, window_key, value, reset_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id, metric, window_key) DO UPDATE
    SET value = EXCLUDED.value, reset_at = EXCLUDED.reset_at
`

const upsertQuotaBatchSQL = `
INSERT INTO gateway_quota_counters (user_id, metric, window_key, value, reset_at)
SELECT u, m, w, v, r
FROM UNNEST($1::text[], $2::text[], $3::text[], $4::float8[], $5::timestamptz[]) AS x(u, m, w, v, r)
ON CONFLICT (user_id, metric, window_key) DO UPDATE
    SET value = EXCLUDED.value, reset_at = EXCLUDED.reset_at
`

const maxQuotaUpsertChunk = 4096

type quotaCounterKey struct {
	userID    string
	metric    string
	windowKey string
}

func dedupQuotaCounters(counters []QuotaCounter) []QuotaCounter {
	if len(counters) <= 1 {
		return counters
	}
	pos := make(map[quotaCounterKey]int, len(counters))
	out := make([]QuotaCounter, 0, len(counters))
	for _, c := range counters {
		k := quotaCounterKey{userID: c.UserID, metric: c.Metric, windowKey: c.WindowKey}
		if idx, ok := pos[k]; ok {
			out[idx] = c
			continue
		}
		pos[k] = len(out)
		out = append(out, c)
	}
	return out
}

func (r *QuotaRepo) UpsertBatch(ctx context.Context, counters []QuotaCounter) error {
	if len(counters) == 0 {
		return nil
	}
	if r.pool.Dialect() == SQLite {
		return r.upsertBatchInOneTx(ctx, counters)
	}
	deduped := dedupQuotaCounters(counters)
	for start := 0; start < len(deduped); start += maxQuotaUpsertChunk {
		chunk := deduped[start:min(start+maxQuotaUpsertChunk, len(deduped))]
		users := make([]string, len(chunk))
		metrics := make([]string, len(chunk))
		windows := make([]string, len(chunk))
		values := make([]float64, len(chunk))
		resets := make([]time.Time, len(chunk))
		for i, c := range chunk {
			users[i] = c.UserID
			metrics[i] = c.Metric
			windows[i] = c.WindowKey
			values[i] = c.Value
			resets[i] = c.ResetAt
		}
		if _, err := r.pool.Exec(ctx, upsertQuotaBatchSQL, users, metrics, windows, values, resets); err != nil {
			return err
		}
	}
	return nil
}

func (r *QuotaRepo) upsertBatchInOneTx(ctx context.Context, counters []QuotaCounter) error {
	batch, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer batch.Rollback(ctx)

	for _, c := range counters {
		_, err := batch.Exec(ctx, upsertQuotaSQL,
			c.UserID, c.Metric, c.WindowKey, c.Value, c.ResetAt,
		)
		if err != nil {
			return err
		}
	}
	return batch.Commit(ctx)
}

const readActiveCountersSQL = `
SELECT user_id, metric, window_key, value, reset_at
FROM gateway_quota_counters
WHERE reset_at > NOW()
  AND user_id = $1
`

func (r *QuotaRepo) ActiveForUser(ctx context.Context, userID string) ([]QuotaCounter, error) {
	rows, err := r.pool.Query(ctx, readActiveCountersSQL, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]QuotaCounter, 0, 8)
	for rows.Next() {
		var c QuotaCounter
		if err := rows.Scan(&c.UserID, &c.Metric, &c.WindowKey, &c.Value, &c.ResetAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteUserQuotaCounters wipes a user's persisted usage counters (used when
// a new billing period starts so the allowance restarts from zero).
func (p *Pool) DeleteUserQuotaCounters(ctx context.Context, userID string) error {
	_, err := p.Exec(ctx, `DELETE FROM gateway_quota_counters WHERE user_id=$1`, userID)
	return err
}
