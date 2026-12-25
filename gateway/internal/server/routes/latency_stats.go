package routes

import (
	"math"

	"github.com/jackc/pgx/v5"
)

const exactLatencyMS = "COALESCE(CAST(latency_ns AS DOUBLE PRECISION) / 1000000, latency_ms)"

const exactFirstTokenMS = "CAST(first_token_ns AS DOUBLE PRECISION) / 1000000"

func latencyStatsSQL(group, where string) string {
	return `SELECT ` + group + `,
		COUNT(*),
		COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY ` + exactLatencyMS + `), 0),
		COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY ` + exactLatencyMS + `), 0),
		COALESCE(percentile_cont(0.99) WITHIN GROUP (ORDER BY ` + exactLatencyMS + `), 0),
		COALESCE(MAX(` + exactLatencyMS + `), 0),
		COUNT(first_token_ns),
		percentile_cont(0.5) WITHIN GROUP (ORDER BY ` + exactFirstTokenMS + `),
		percentile_cont(0.95) WITHIN GROUP (ORDER BY ` + exactFirstTokenMS + `),
		percentile_cont(0.99) WITHIN GROUP (ORDER BY ` + exactFirstTokenMS + `)
	FROM gateway_usage_events
	WHERE ` + where + ` AND latency_ms IS NOT NULL
	GROUP BY ` + group + `
	ORDER BY 2 DESC
	LIMIT 50`
}

func msToNS(ms float64) int64 { return int64(math.Round(ms * 1e6)) }

func scanLatencyStats(rows pgx.Rows, keys ...string) []map[string]any {
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var name *string
		var samples, firstSamples int64
		var p50, p95, p99, maxMS float64
		var f50, f95, f99 *float64
		if rows.Scan(&name, &samples, &p50, &p95, &p99, &maxMS, &firstSamples, &f50, &f95, &f99) != nil {
			continue
		}
		label := "unknown"
		if name != nil {
			label = *name
		}
		row := map[string]any{
			"samples": samples,
			"p50_ms":  int64(math.Round(p50)), "p95_ms": int64(math.Round(p95)), "p99_ms": int64(math.Round(p99)), "max_ms": int64(math.Round(maxMS)),
			"p50_ns": msToNS(p50), "p95_ns": msToNS(p95), "p99_ns": msToNS(p99), "max_ns": msToNS(maxMS),
			"first_token_samples": firstSamples,
		}
		for k, v := range map[string]*float64{"first_token_p50_ns": f50, "first_token_p95_ns": f95, "first_token_p99_ns": f99} {
			if v != nil {
				row[k] = msToNS(*v)
			} else {
				row[k] = nil
			}
		}
		for _, k := range keys {
			row[k] = label
		}
		out = append(out, row)
	}
	return out
}
