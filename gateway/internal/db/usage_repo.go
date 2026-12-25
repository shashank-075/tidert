package db

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type UsageEvent struct {
	UserID           string
	RunID            *string
	AgentID          *string
	AgentRole        *string
	AppID            *string
	ExternalSID      *string
	APIKeyID         *string
	Provider         string
	Model            string
	Kind             string
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  int
	CacheWriteTokens int
	TotalTokens      int
	AudioSeconds     float64
	// WebSearches is the number of web searches billed for the call; kept in
	// the cost breakdown, not a column.
	WebSearches   int
	LatencyMS     int64
	LatencyNS     int64
	CostBreakdown map[string]any
	TotalCostUSD  float64
	// UpstreamCostUSD is what the provider charged; TotalCostUSD is what the
	// user is billed, margin included.
	UpstreamCostUSD      float64
	ErrorClass           *string
	ErrorCode            *string // fine-grained: rate_limit|auth|billing|upstream_5xx|bad_request|network
	UpstreamStatus       *int    // provider HTTP status (e.g. 429); nil for a network/timeout error
	ErrorDetail          *string // raw upstream message, truncated; nil when none
	ServedBy             string
	Attempts             int
	FailoverTrail        []string
	TruncatedDropped     int
	CacheHit             bool
	EffectiveTokensTotal int
	EndUser              *string // end user of a published project; nil otherwise
	TraceID              *string
	ParentSpanID         *string
	ClientVersion        *string
	Experiment           *string
	Variant              *string
	FinishReason         string
	FirstTokenMS         int64
	FirstTokenNS         int64
	Temperature          *float64
	MaxTokens            int
	ToolsOffered         int
	// ContextParts is what the prompt was made of. It is computed by whoever reads it, off the request's path, and
	// never stored with the usage row.
	ContextParts func() map[string]any
	CallID       string
	At           time.Time
	// UsageSource says who counted the tokens: "provider" (or empty) when the provider reported them, "estimate" when
	// it sent none and the gateway estimated them.
	UsageSource string
}

// A project's events are stored under its creator (user_id references an
// account) and tagged with the project; see migration 025.

type UsageRepo struct {
	pool *Pool
}

func NewUsageRepo(pool *Pool) *UsageRepo { return &UsageRepo{pool: pool} }

// total_tokens is a GENERATED column in gateway_usage_events: prompt + completion + cache read + cache write. Since
// prompt_tokens already holds the cached tokens, it counts them twice: a token count reads prompt_tokens +
// completion_tokens instead. We cannot INSERT a value into it.
const insertUsageEventSQL = `
INSERT INTO gateway_usage_events (
    user_id, run_id, agent_id, agent_role, app_id, external_sid, api_key_id,
    provider, model, kind,
    prompt_tokens, completion_tokens,
    cache_read_tokens, cache_write_tokens,
    audio_seconds,
    latency_ms, cost_breakdown, total_cost_usd, error_class,
    served_by, attempts, failover_trail,
    truncated_dropped, cache_hit,
    effective_tokens_total,
    error_code, upstream_status, error_detail,
    end_user, project_account, upstream_cost_usd,
    trace_id, parent_span_id,
    client_version, experiment, variant,
    created_at, usage_source,
    latency_ns, first_token_ns
) VALUES (
    CASE WHEN $30::text IS NULL THEN $1
         ELSE (SELECT owner_user_id FROM gateway_project_accounts WHERE id = $30::text) END,
    $2, $3, $4, $5, $6, $7,
    $8, $9, $10,
    $11, $12,
    $13, $14,
    $15,
    $16, $17::JSONB, $18, $19,
    $20, $21, $22::JSONB,
    $23, $24,
    $25,
    $26, $27, $28,
    $29, $30::text, $31,
    $32, $33,
    $34, $35, $36,
    $37, $38,
    $39, $40
)
`

func (r *UsageRepo) Insert(ctx context.Context, e UsageEvent) error {
	if len(e.CostBreakdown) == 0 && e.TotalCostUSD > 0 {
		provider := e.Provider
		if provider == "" {
			provider = "unknown"
		}
		e.CostBreakdown = map[string]any{provider: map[string]any{"total_usd": e.TotalCostUSD}}
	}
	_, err := r.pool.Exec(ctx, insertUsageEventSQL, usageArgs(e)...)
	return err
}

// usageArgs are the 40 parameters of one usage row, in insertUsageEventSQL order.
func usageArgs(e UsageEvent) []any {
	if len(e.CostBreakdown) == 0 && e.TotalCostUSD > 0 {
		provider := e.Provider
		if provider == "" {
			provider = "unknown"
		}
		e.CostBreakdown = map[string]any{provider: map[string]any{"total_usd": e.TotalCostUSD}}
	}
	costJSON := []byte("{}")
	if len(e.CostBreakdown) > 0 {
		if b, err := json.Marshal(e.CostBreakdown); err == nil {
			costJSON = b
		}
	}
	trailJSON := []byte("[]")
	if len(e.FailoverTrail) > 0 {
		if b, err := json.Marshal(e.FailoverTrail); err == nil {
			trailJSON = b
		}
	}
	var project *string
	if IsProjectAccount(e.UserID) {
		p := e.UserID
		project = &p
	}
	return []any{
		e.UserID, e.RunID, e.AgentID, e.AgentRole, e.AppID, e.ExternalSID, e.APIKeyID,
		e.Provider, e.Model, e.Kind,
		e.PromptTokens, e.CompletionTokens,
		e.CacheReadTokens, e.CacheWriteTokens,
		e.AudioSeconds,
		e.LatencyMS, string(costJSON), e.TotalCostUSD, e.ErrorClass,
		e.ServedBy, e.Attempts, string(trailJSON),
		e.TruncatedDropped, e.CacheHit,
		e.EffectiveTokensTotal,
		e.ErrorCode, e.UpstreamStatus, e.ErrorDetail,
		e.EndUser, project, e.UpstreamCostUSD,
		e.TraceID, e.ParentSpanID,
		e.ClientVersion, e.Experiment, e.Variant,
		callTime(e.At), usageSource(e.UsageSource),
		nsOrNull(e.LatencyNS), nsOrNull(e.FirstTokenNS),
	}
}

// callTime is when the call ended, as the recorder stamped it, so the row
// keeps the call's own time and not the moment a batch was written.
func callTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now().UTC()
	}
	return at.UTC()
}

const usageArgCount = 40

// MaxUsageBatch is the most rows one InsertBatch writes in a statement.
const MaxUsageBatch = 256

var (
	usageHead, usageRow = splitUsageInsert()
	usageParam          = regexp.MustCompile(`\$(\d+)`)
	usageBatchSQL       sync.Map // rows -> statement
)

// UsageEstimated marks a usage row whose provider reported no tokens, for a model whose maker publishes no tokenizer:
// the gateway keeps a count in the nearest vocabulary to bill it, and never shows it as a measure.
const UsageEstimated = "estimate"

// UsageCounted marks a usage row whose provider reported no tokens: the gateway counted what was sent and generated
// with the model's own tokenizer.
const UsageCounted = "counted"

func usageSource(s string) string {
	if s == "" {
		return "provider"
	}
	return s
}

func splitUsageInsert() (string, string) {
	i := strings.Index(insertUsageEventSQL, ") VALUES (")
	return insertUsageEventSQL[:i+len(") VALUES ")], strings.TrimSpace(insertUsageEventSQL[i+len(") VALUES "):])
}

func usageBatchStatement(rows int) string {
	if v, ok := usageBatchSQL.Load(rows); ok {
		return v.(string)
	}
	var b strings.Builder
	b.WriteString(usageHead)
	for i := 0; i < rows; i++ {
		if i > 0 {
			b.WriteString(",\n")
		}
		off := i * usageArgCount
		b.WriteString(usageParam.ReplaceAllStringFunc(usageRow, func(m string) string {
			n, _ := strconv.Atoi(m[1:])
			return "$" + strconv.Itoa(n+off)
		}))
	}
	stmt := b.String()
	usageBatchSQL.Store(rows, stmt)
	return stmt
}

// InsertBatch writes several usage rows: on Postgres in one statement of at
// most MaxUsageBatch rows, on SQLite as single inserts in one transaction,
// which is what costs there.
func (r *UsageRepo) InsertBatch(ctx context.Context, events []UsageEvent) error {
	if r.pool.Dialect() == SQLite {
		return r.insertBatchInOneTx(ctx, events)
	}
	for len(events) > 0 {
		n := min(len(events), MaxUsageBatch)
		args := make([]any, 0, n*usageArgCount)
		for _, e := range events[:n] {
			args = append(args, usageArgs(e)...)
		}
		if _, err := r.pool.Exec(ctx, usageBatchStatement(n), args...); err != nil {
			return err
		}
		events = events[n:]
	}
	return nil
}

func (r *UsageRepo) insertBatchInOneTx(ctx context.Context, events []UsageEvent) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit
	for _, e := range events {
		if _, err := tx.Exec(ctx, insertUsageEventSQL, usageArgs(e)...); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func nsOrNull(ns int64) any {
	if ns <= 0 {
		return nil
	}
	return ns
}
