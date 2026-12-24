package traces

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/safego"
)

type Options struct {
	RetentionDays    int
	QueueSize        int
	Workers          int
	BatchSize        int
	MaxSpansPerTrace int
	ContentQueue     int
	ContentMaxBytes  int
	// VerifyAfter is how long a resolved failure cause must not fail again before Failures reads it as verified.
	VerifyAfter time.Duration
	Now         func() time.Time
}

type Store struct {
	pool    *db.Pool
	opt     Options
	queue   chan []Span
	content chan Content
	wg      sync.WaitGroup
	stopped atomic.Bool
	closing sync.RWMutex
	dropped atomic.Int64
	written atomic.Int64
}

const spanColumns = 17

func NewStore(pool *db.Pool, opt Options) *Store {
	if opt.QueueSize <= 0 {
		opt.QueueSize = 4096
	}
	if opt.Workers <= 0 {
		opt.Workers = 2
	}
	if opt.BatchSize <= 0 || opt.BatchSize*spanColumns > 60000 {
		opt.BatchSize = 500
	}
	if opt.RetentionDays < 0 {
		opt.RetentionDays = 7
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	s := &Store{pool: pool, opt: opt, queue: make(chan []Span, opt.QueueSize)}
	for i := 0; i < opt.Workers; i++ {
		s.wg.Add(1)
		safego.Go("traces.store.worker", s.worker)
	}
	s.startContent()
	return s
}

// Record queues spans for writing and never waits: a full queue drops them.
// It returns how many spans it refused at once: outside the retention window,
// without an owner, or with the queue full.
func (s *Store) Record(spans []Span) (refused int) {
	if s == nil || len(spans) == 0 {
		return 0
	}
	now := s.opt.Now()
	lo := now.AddDate(0, 0, -s.ingestDays()).UnixNano()
	hi := now.Add(24 * time.Hour).UnixNano()
	kept := spans[:0:0]
	for _, sp := range spans {
		if sp.StartNs >= lo && sp.StartNs < hi && sp.OwnerID != "" {
			kept = append(kept, sp)
		}
	}
	refused = len(spans) - len(kept)
	if refused > 0 {
		s.dropped.Add(int64(refused))
	}
	if len(kept) == 0 {
		return refused
	}
	s.closing.RLock()
	defer s.closing.RUnlock()
	if s.stopped.Load() {
		s.dropped.Add(int64(len(kept)))
		return len(spans)
	}
	select {
	case s.queue <- kept:
		return refused
	default:
		s.dropped.Add(int64(len(kept)))
		return len(spans)
	}
}

func (s *Store) Dropped() int64 { return s.dropped.Load() }

func (s *Store) Pool() *db.Pool { return s.pool }
func (s *Store) Written() int64 { return s.written.Load() }

func (s *Store) Shutdown() {
	s.closing.Lock()
	if !s.stopped.Swap(true) {
		close(s.queue)
		if s.content != nil {
			close(s.content)
		}
	}
	s.closing.Unlock()
	s.wg.Wait()
}

func (s *Store) worker() {
	defer s.wg.Done()
	batch := make([]Span, 0, s.opt.BatchSize)
	for spans := range s.queue {
		batch = append(batch[:0], spans...)
	gather:
		for len(batch) < s.opt.BatchSize {
			select {
			case more, ok := <-s.queue:
				if !ok {
					break gather
				}
				batch = append(batch, more...)
			default:
				break gather
			}
		}
		for len(batch) > 0 {
			n := min(len(batch), s.opt.BatchSize)
			s.write(batch[:n])
			batch = batch[n:]
		}
	}
}

// refuseForeignSpans keeps a trace to its first exporter: nobody else can add spans to it.
// The calls the gateway served are always kept and never make their caller the owner. An application often exports a
// turn with its own key and makes the model calls of that turn as its user.
func (s *Store) refuseForeignSpans(ctx context.Context, batch []Span) []Span {
	owners := map[string]string{}
	var ids []any
	for _, sp := range batch {
		if _, seen := owners[sp.TraceID]; !sp.recorded && !seen {
			owners[sp.TraceID] = sp.OwnerID
			ids = append(ids, sp.TraceID)
		}
	}
	if len(ids) == 0 || s.pool == nil {
		return batch
	}
	marks := make([]string, len(ids))
	for i := range ids {
		marks[i] = "$" + strconv.Itoa(i+2)
	}
	rows, err := s.pool.Query(ctx, `SELECT trace_id, MIN(owner_id) FROM gateway_trace_spans
		WHERE service <> $1 AND trace_id IN (`+strings.Join(marks, ",")+`) GROUP BY trace_id`, append([]any{gatewayService}, ids...)...)
	if err == nil {
		for rows.Next() {
			var id, owner string
			if rows.Scan(&id, &owner) == nil && owner != "" {
				owners[id] = owner
			}
		}
		rows.Close()
	}
	kept := make([]Span, 0, len(batch))
	for _, sp := range batch {
		if sp.recorded || owners[sp.TraceID] == sp.OwnerID {
			kept = append(kept, sp)
		}
	}
	if refused := len(batch) - len(kept); refused > 0 {
		s.dropped.Add(int64(refused))
		log.Warn().Int("spans", refused).Msg("trace spans refused: their trace belongs to another exporter")
	}
	return kept
}

func (s *Store) write(batch []Span) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	batch = s.refuseForeignSpans(ctx, batch)
	if len(batch) == 0 {
		return
	}
	for i := range batch {
		batch[i].finish()
	}
	err := s.insert(ctx, batch)
	if err != nil && s.pool.Dialect() == db.Postgres {
		days := map[string]bool{}
		for _, sp := range batch {
			days[time.Unix(0, sp.StartNs).UTC().Format("2006-01-02")] = true
		}
		for d := range days {
			_ = s.createDay(ctx, d)
		}
		err = s.insert(ctx, batch)
	}
	if err != nil {
		s.dropped.Add(int64(len(batch)))
		log.Warn().Err(err).Int("spans", len(batch)).Msg("trace spans dropped: the store refused the batch")
		return
	}
	s.written.Add(int64(len(batch)))
}

func (s *Store) insert(ctx context.Context, batch []Span) error {
	var b strings.Builder
	b.WriteString(`INSERT INTO gateway_trace_spans (trace_id, span_id, parent_span_id, owner_id, service, name, start_ns, end_ns, status_code, status_message, is_error, cost_usd, app_id, session_id, user_id, attributes, events) VALUES `)
	args := make([]any, 0, len(batch)*spanColumns)
	for i, sp := range batch {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("(")
		for c := 1; c <= spanColumns; c++ {
			if c > 1 {
				b.WriteString(",")
			}
			b.WriteString("$" + strconv.Itoa(i*spanColumns+c))
			if c >= spanColumns-1 {
				b.WriteString("::JSONB")
			}
		}
		b.WriteString(")")
		attrs, err := json.Marshal(sp.Attributes)
		if err != nil {
			attrs = []byte("{}")
		}
		var events any
		if len(sp.Events) > 0 {
			if raw, err := json.Marshal(sp.Events); err == nil {
				events = string(raw)
			}
		}
		args = append(args, sp.TraceID, sp.SpanID, nullable(sp.ParentSpanID), sp.OwnerID, sp.Service, sp.Name, sp.StartNs, sp.EndNs,
			sp.StatusCode, nullable(sp.StatusMessage), sp.IsError, sp.CostUSD, nullable(sp.AppID), nullable(sp.SessionID), nullable(sp.UserID), string(attrs), events)
	}
	b.WriteString(" ON CONFLICT DO NOTHING")
	_, err := s.pool.Exec(ctx, b.String(), args...)
	return err
}

func nullable(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

type Filter struct {
	OwnerID    string
	AppID      string
	SessionID  string
	UserID     string
	Tool       string
	ToolFailed bool
	Model      string
	ErrorText  string
	MinCostUSD float64
	MinDurNs   int64
	ErrorsOnly bool
	SinceNs    int64
	// UntilNs ends the period: only traces started before it (0: no end).
	UntilNs  int64
	BeforeNs int64
	BeforeID string
	Limit    int
}

type Summary struct {
	TraceID   string  `json:"trace_id"`
	Name      string  `json:"name"`
	Service   string  `json:"service"`
	AppID     string  `json:"app_id,omitempty"`
	SessionID string  `json:"session_id,omitempty"`
	UserID    string  `json:"user_id,omitempty"`
	StartNs   int64   `json:"start_ns"`
	EndNs     int64   `json:"end_ns"`
	Spans     int     `json:"spans"`
	Errors    int     `json:"errors"`
	CostUSD   float64 `json:"cost_usd"`
}

func (s *Store) List(ctx context.Context, f Filter) ([]Summary, bool, error) {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	where := []string{"r.parent_span_id IS NULL", "r.start_ns >= $1"}
	args := []any{f.SinceNs}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.UntilNs > 0 {
		add("r.start_ns < ?", f.UntilNs)
	}
	if f.OwnerID != "" {
		add("r.owner_id = ?", f.OwnerID)
	}
	if f.AppID != "" {
		add("r.app_id = ?", f.AppID)
	}
	if f.SessionID != "" {
		add("r.session_id = ?", f.SessionID)
	}
	if f.UserID != "" {
		add("r.user_id = ?", f.UserID)
	}
	if f.BeforeNs > 0 {
		args = append(args, f.BeforeNs, f.BeforeID)
		n := len(args)
		where = append(where, fmt.Sprintf("(r.start_ns < $%d OR (r.start_ns = $%d AND r.trace_id < $%d))", n-1, n-1, n))
	}
	if f.ErrorsOnly {
		where = append(where, "EXISTS (SELECT 1 FROM gateway_trace_spans e WHERE e.trace_id = r.trace_id AND e.is_error)")
	}
	if f.Tool != "" {
		cond := "EXISTS (SELECT 1 FROM gateway_trace_spans e WHERE e.trace_id = r.trace_id AND e.name = ?"
		if f.ToolFailed {
			cond += " AND e.is_error"
		}
		add(cond+")", "tool "+f.Tool)
	}
	if f.Model != "" {
		add("EXISTS (SELECT 1 FROM gateway_trace_spans e WHERE e.trace_id = r.trace_id AND e.name = ?)", "chat "+f.Model)
	}
	if f.ErrorText != "" {
		esc := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(f.ErrorText))
		add(`EXISTS (SELECT 1 FROM gateway_trace_spans e WHERE e.trace_id = r.trace_id AND e.is_error AND LOWER(COALESCE(e.status_message, '')) LIKE ? ESCAPE '\')`, "%"+esc+"%")
	}
	if f.MinDurNs > 0 {
		add("(r.end_ns - r.start_ns) >= ?", f.MinDurNs)
	}
	if f.MinCostUSD > 0 {
		add("(SELECT COALESCE(SUM(c.cost_usd), 0) FROM gateway_trace_spans c WHERE c.trace_id = r.trace_id) >= ?", f.MinCostUSD)
	}
	args = append(args, f.Limit+1)
	rows, err := s.pool.Query(ctx, `SELECT r.trace_id, r.name, r.service, COALESCE(r.app_id, ''), COALESCE(r.session_id, ''), COALESCE(r.user_id, ''), r.start_ns, r.end_ns
		FROM gateway_trace_spans r WHERE `+strings.Join(where, " AND ")+`
		ORDER BY r.start_ns DESC, r.trace_id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, false, err
	}
	var out []Summary
	seen := map[string]bool{}
	for rows.Next() {
		var sm Summary
		if err := rows.Scan(&sm.TraceID, &sm.Name, &sm.Service, &sm.AppID, &sm.SessionID, &sm.UserID, &sm.StartNs, &sm.EndNs); err != nil {
			rows.Close()
			return nil, false, err
		}
		if !seen[sm.TraceID] {
			seen[sm.TraceID] = true
			out = append(out, sm)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	if len(out) == 0 {
		return out, false, nil
	}
	ids := make([]string, len(out))
	idx := map[string]int{}
	for i, sm := range out {
		ids[i] = sm.TraceID
		idx[sm.TraceID] = i
	}
	aggSQL := `SELECT trace_id, COUNT(*), SUM(CASE WHEN is_error THEN 1 ELSE 0 END), SUM(cost_usd), MIN(start_ns), MAX(end_ns)
		FROM gateway_trace_spans WHERE trace_id = ANY($1) AND start_ns >= $2`
	aggArgs := []any{ids, f.SinceNs}
	if f.OwnerID != "" {
		aggSQL += " AND owner_id = $3"
		aggArgs = append(aggArgs, f.OwnerID)
	}
	aggSQL += " GROUP BY trace_id"
	agg, err := s.pool.Query(ctx, aggSQL, aggArgs...)
	if err != nil {
		return nil, false, err
	}
	defer agg.Close()
	for agg.Next() {
		var id string
		var n, e int
		var cost float64
		var lo, hi int64
		if err := agg.Scan(&id, &n, &e, &cost, &lo, &hi); err != nil {
			return nil, false, err
		}
		if i, ok := idx[id]; ok {
			out[i].Spans, out[i].Errors, out[i].CostUSD = n, e, cost
			out[i].StartNs = min(out[i].StartNs, lo)
			out[i].EndNs = max(out[i].EndNs, hi)
		}
	}
	return out, more, agg.Err()
}

func (s *Store) Get(ctx context.Context, traceID string) ([]Span, bool, error) {
	return s.GetForOwner(ctx, traceID, "")
}

func (s *Store) GetForOwner(ctx context.Context, traceID, ownerID string) ([]Span, bool, error) {
	limit := s.opt.MaxSpansPerTrace
	if limit <= 0 {
		limit = 10000
	}
	var q string
	var args []any
	if ownerID != "" {
		q = `SELECT trace_id, span_id, COALESCE(parent_span_id, ''), service, name, start_ns, end_ns, status_code, COALESCE(status_message, ''), is_error, cost_usd, COALESCE(app_id, ''), COALESCE(session_id, ''), COALESCE(user_id, ''), attributes, events
			FROM gateway_trace_spans WHERE trace_id = $1 AND owner_id = $3 ORDER BY start_ns, span_id LIMIT $2`
		args = []any{traceID, limit + 1, ownerID}
	} else {
		q = `SELECT trace_id, span_id, COALESCE(parent_span_id, ''), service, name, start_ns, end_ns, status_code, COALESCE(status_message, ''), is_error, cost_usd, COALESCE(app_id, ''), COALESCE(session_id, ''), COALESCE(user_id, ''), attributes, events
			FROM gateway_trace_spans WHERE trace_id = $1 ORDER BY start_ns, span_id LIMIT $2`
		args = []any{traceID, limit + 1}
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []Span
	for rows.Next() {
		var sp Span
		var attrs, events []byte
		if err := rows.Scan(&sp.TraceID, &sp.SpanID, &sp.ParentSpanID, &sp.Service, &sp.Name, &sp.StartNs, &sp.EndNs, &sp.StatusCode, &sp.StatusMessage, &sp.IsError, &sp.CostUSD, &sp.AppID, &sp.SessionID, &sp.UserID, &attrs, &events); err != nil {
			return nil, false, err
		}
		if json.Unmarshal(attrs, &sp.Attributes) != nil || sp.Attributes == nil {
			sp.Attributes = map[string]any{}
		}
		if len(events) > 0 {
			_ = json.Unmarshal(events, &sp.Events)
		}
		out = append(out, sp)
	}
	truncated := len(out) > limit
	if truncated {
		out = out[:limit]
	}
	return out, truncated, rows.Err()
}

type ErrorCount struct {
	Message string `json:"message"`
	Count   int    `json:"count"`
	TraceID string `json:"trace_id"`
	// LastNs is when this error last happened; TraceID is that trace.
	LastNs int64 `json:"last_ns"`
}

type StepStats struct {
	Name      string       `json:"name"`
	Calls     int          `json:"calls"`
	Errors    int          `json:"errors"`
	CostUSD   float64      `json:"cost_usd"`
	AvgMs     float64      `json:"avg_ms"`
	P50Ms     float64      `json:"p50_ms"`
	P95Ms     float64      `json:"p95_ms"`
	MaxMs     float64      `json:"max_ms"`
	TopErrors []ErrorCount `json:"top_errors"`
	durs      []float64
	errs      map[string]*ErrorCount
}

// Stats sums up the tool and model calls started in [sinceNs, untilNs), reading at
// most limit spans, the most recent first.
func (s *Store) Stats(ctx context.Context, sinceNs, untilNs int64, limit int) (tools, models []StepStats, sampled int, err error) {
	return s.StatsFiltered(ctx, sinceNs, untilNs, "", limit)
}

func (s *Store) StatsFiltered(ctx context.Context, sinceNs, untilNs int64, ownerID string, limit int) (tools, models []StepStats, sampled int, err error) {
	var q string
	var args []any
	if ownerID != "" {
		q = `SELECT trace_id, name, start_ns, end_ns, is_error, COALESCE(status_message, ''), cost_usd
			FROM gateway_trace_spans
			WHERE owner_id = $4 AND start_ns >= $1 AND start_ns < $3 AND (name LIKE 'tool %' OR name LIKE 'chat %')
			ORDER BY start_ns DESC LIMIT $2`
		args = []any{sinceNs, limit, untilNs, ownerID}
	} else {
		q = `SELECT trace_id, name, start_ns, end_ns, is_error, COALESCE(status_message, ''), cost_usd
			FROM gateway_trace_spans
			WHERE start_ns >= $1 AND start_ns < $3 AND (name LIKE 'tool %' OR name LIKE 'chat %')
			ORDER BY start_ns DESC LIMIT $2`
		args = []any{sinceNs, limit, untilNs}
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	byName := map[string]*StepStats{}
	var order []string
	for rows.Next() {
		var traceID, name, msg string
		var start, end int64
		var isErr bool
		var cost float64
		if err := rows.Scan(&traceID, &name, &start, &end, &isErr, &msg, &cost); err != nil {
			return nil, nil, 0, err
		}
		sampled++
		st := byName[name]
		if st == nil {
			st = &StepStats{Name: name, errs: map[string]*ErrorCount{}}
			byName[name] = st
			order = append(order, name)
		}
		st.Calls++
		st.CostUSD += cost
		st.durs = append(st.durs, float64(end-start)/1e6)
		if isErr {
			st.Errors++
			key := errorKey(msg)
			ec := st.errs[key]
			if ec == nil {
				ec = &ErrorCount{Message: key, TraceID: traceID, LastNs: start}
				st.errs[key] = ec
			}
			ec.Count++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, 0, err
	}
	tools, models = []StepStats{}, []StepStats{}
	for _, name := range order {
		st := byName[name]
		sort.Float64s(st.durs)
		var sum float64
		for _, d := range st.durs {
			sum += d
		}
		st.AvgMs = sum / float64(len(st.durs))
		st.P50Ms = quantile(st.durs, 0.5)
		st.P95Ms = quantile(st.durs, 0.95)
		st.MaxMs = st.durs[len(st.durs)-1]
		st.TopErrors = []ErrorCount{}
		for _, ec := range st.errs {
			st.TopErrors = append(st.TopErrors, *ec)
		}
		sort.Slice(st.TopErrors, func(i, j int) bool { return st.TopErrors[i].Count > st.TopErrors[j].Count })
		if len(st.TopErrors) > 3 {
			st.TopErrors = st.TopErrors[:3]
		}
		if strings.HasPrefix(name, "tool ") {
			st.Name = strings.TrimPrefix(name, "tool ")
			tools = append(tools, *st)
		} else {
			st.Name = strings.TrimPrefix(name, "chat ")
			models = append(models, *st)
		}
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Calls > tools[j].Calls })
	sort.Slice(models, func(i, j int) bool { return models[i].Calls > models[j].Calls })
	return tools, models, sampled, nil
}

func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(q * float64(len(sorted)-1))
	return sorted[i]
}

func errorKey(msg string) string {
	text := msg
	if i := strings.Index(text, `"message":"`); i >= 0 {
		text = text[i+len(`"message":"`):]
		if j := strings.Index(text, `"`); j >= 0 {
			text = text[:j]
		}
	} else if i := strings.Index(text, ": "); i >= 0 && strings.HasPrefix(text, "tool=") {
		text = text[i+2:]
	}
	if i := strings.IndexAny(text, ".:\n"); i > 0 {
		text = text[:i]
	}
	if len(text) > 160 {
		text = text[:160]
	}
	if text == "" {
		return "failed"
	}
	return text
}

func (s *Store) ingestDays() int {
	if s.opt.RetentionDays > 0 {
		return s.opt.RetentionDays
	}
	return 7
}

func (s *Store) KeptForever() bool { return s.opt.RetentionDays == 0 }
