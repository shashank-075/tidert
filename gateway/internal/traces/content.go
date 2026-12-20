package traces

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/safego"
)

// Content is what a model call received and answered. Input is the request
// body as the client sent it; Output is either text or a value marshalled to
// JSON by the writer, off the request path.
type Content struct {
	SpanID  string
	TraceID string
	StartNs int64
	Input   []byte
	Output  any
}

type StoredContent struct {
	Input     string `json:"input"`
	Output    string `json:"output"`
	InputLen  int    `json:"input_bytes"`
	OutputLen int    `json:"output_bytes"`
	Truncated bool   `json:"truncated"`
}

var ErrNoContent = errors.New("traces: no content stored for this call")

// NewCallID names a model call before it is recorded, so its content and its
// span share one id.
func NewCallID() string { return randomHex(8) }

func (s *Store) startContent() {
	if s.opt.ContentQueue <= 0 {
		return
	}
	s.content = make(chan Content, s.opt.ContentQueue)
	s.wg.Add(1)
	safego.Go("traces.content.worker", s.contentWorker)
}

// OfferContent queues a call's content and never waits: when content capture
// is off it does nothing, and a full queue drops the content.
func (s *Store) OfferContent(c Content) {
	if s == nil || s.content == nil || s.stopped.Load() {
		return
	}
	s.closing.RLock()
	defer s.closing.RUnlock()
	if s.stopped.Load() {
		return
	}
	select {
	case s.content <- c:
	default:
		s.dropped.Add(1)
	}
}

func (s *Store) contentWorker() {
	defer s.wg.Done()
	for c := range s.content {
		out := ""
		switch v := c.Output.(type) {
		case string:
			out = v
		case nil:
		default:
			if b, err := json.Marshal(v); err == nil {
				out = string(b)
			}
		}
		in, inTrunc := cut(string(c.Input), s.opt.ContentMaxBytes)
		outCut, outTrunc := cut(out, s.opt.ContentMaxBytes)
		_, err := s.pool.Exec(context.Background(), `INSERT INTO gateway_trace_content (span_id, trace_id, start_ns, input, output, input_bytes, output_bytes, truncated)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (span_id) DO NOTHING`,
			c.SpanID, nullable(c.TraceID), c.StartNs, in, outCut, len(c.Input), len(out), inTrunc || outTrunc)
		if err != nil {
			log.Warn().Err(err).Msg("traces: could not store a call's content")
		}
	}
}

func cut(v string, max int) (string, bool) {
	if max <= 0 || len(v) <= max {
		return v, false
	}
	return v[:max], true
}

// CallContent returns what a stored model call received and answered.
func (s *Store) CallContent(ctx context.Context, spanID string) (StoredContent, error) {
	var c StoredContent
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(input, ''), COALESCE(output, ''), input_bytes, output_bytes, truncated FROM gateway_trace_content WHERE span_id = $1`, spanID).
		Scan(&c.Input, &c.Output, &c.InputLen, &c.OutputLen, &c.Truncated)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNoContent
	}
	return c, err
}

func (s *Store) CallContentForOwner(ctx context.Context, spanID, ownerID string) (StoredContent, error) {
	var c StoredContent
	err := s.pool.QueryRow(ctx, `SELECT COALESCE(c.input, ''), COALESCE(c.output, ''), c.input_bytes, c.output_bytes, c.truncated
		FROM gateway_trace_content c
		WHERE c.span_id = $1 AND EXISTS (
			SELECT 1 FROM gateway_trace_spans s WHERE s.span_id = c.span_id AND s.owner_id = $2
		)`, spanID, ownerID).
		Scan(&c.Input, &c.Output, &c.InputLen, &c.OutputLen, &c.Truncated)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNoContent
	}
	return c, err
}

// ContentEnabled says whether this gateway keeps what model calls received and answered.
func (s *Store) ContentEnabled() bool { return s != nil && s.content != nil }

func (s *Store) sweepContent(ctx context.Context, cutoffNs int64) {
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_trace_content WHERE start_ns < $1`, cutoffNs); err != nil {
		log.Warn().Err(err).Msg("traces: content retention sweep failed")
	}
}
