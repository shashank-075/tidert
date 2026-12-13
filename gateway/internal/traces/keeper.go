package traces

import (
	"context"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/safego"
)

const keeperInterval = time.Hour

func (s *Store) createDay(ctx context.Context, day string) error {
	_, err := s.pool.Exec(ctx, `SELECT gateway_create_trace_partition($1::date)`, day)
	return err
}

// Keep makes the store's days ready ahead of time and removes what is past
// the retention: a whole daily partition on Postgres, rows on SQLite.
func (s *Store) Keep(ctx context.Context) {
	safego.GoForever(ctx, "traces.keeper", func() {
		s.KeepOnce(ctx)
		t := time.NewTicker(keeperInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.KeepOnce(ctx)
			}
		}
	})
}

func (s *Store) KeepOnce(ctx context.Context) {
	now := s.opt.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	cutoff := today.AddDate(0, 0, -s.ingestDays())
	forever := s.opt.RetentionDays == 0
	if !forever {
		s.sweepContent(ctx, cutoff.UnixNano())
	}
	if s.pool.Dialect() != db.Postgres {
		if forever {
			return
		}
		if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_trace_spans WHERE start_ns < $1`, cutoff.UnixNano()); err != nil {
			log.Warn().Err(err).Msg("traces: retention sweep failed")
		}
		return
	}
	for d := cutoff; !d.After(today.AddDate(0, 0, 2)); d = d.AddDate(0, 0, 1) {
		if err := s.createDay(ctx, d.Format("2006-01-02")); err != nil {
			log.Warn().Err(err).Str("day", d.Format("2006-01-02")).Msg("traces: could not create a partition")
			break
		}
	}
	if forever {
		return
	}
	rows, err := s.pool.Query(ctx, `SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_class p ON p.oid = i.inhparent WHERE p.relname = 'gateway_trace_spans'`)
	if err != nil {
		log.Warn().Err(err).Msg("traces: could not list partitions")
		return
	}
	var old []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			continue
		}
		day, err := time.Parse("20060102", strings.TrimPrefix(name, "gateway_trace_spans_"))
		if err == nil && day.Before(cutoff) {
			old = append(old, name)
		}
	}
	rows.Close()
	for _, name := range old {
		if _, err := s.pool.Exec(ctx, `DROP TABLE IF EXISTS "`+name+`"`); err != nil {
			log.Warn().Err(err).Str("partition", name).Msg("traces: could not drop an expired partition")
		}
	}
}
