//go:build integration

package traces_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
	"github.com/tidert/tidert/gateway/internal/traces"
)

func newStore(t *testing.T, now time.Time) (*traces.Store, context.Context) {
	t.Helper()
	pool, ctx := dbtest.Open(t)
	s := traces.NewStore(pool, traces.Options{RetentionDays: 7, Workers: 1, BatchSize: 50, Now: func() time.Time { return now }})
	s.KeepOnce(ctx)
	t.Cleanup(s.Shutdown)
	return s, ctx
}

func span(trace, id, parent string, start time.Time, ms int, cost float64, err bool) traces.Span {
	sp := traces.Span{TraceID: trace, SpanID: id, ParentSpanID: parent, OwnerID: "u1", Service: "tide", Name: "agent turn",
		StartNs: start.UnixNano(), EndNs: start.Add(time.Duration(ms) * time.Millisecond).UnixNano(), CostUSD: cost, IsError: err,
		AppID: "support", SessionID: "s1", Attributes: map[string]any{"tide.agent_id": "assistant"}}
	return sp
}

func waitWritten(t *testing.T, s *traces.Store, n int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for s.Written()+s.Dropped() < n {
		if time.Now().After(deadline) {
			t.Fatalf("written %d, dropped %d, want %d", s.Written(), s.Dropped(), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func trace(i int) string { return fmt.Sprintf("%032x", i+1) }

func TestStore_ATraceIsReadBackWholeWithItsTreeAndCost(t *testing.T) {
	now := time.Now().UTC()
	s, ctx := newStore(t, now)
	tid := trace(0)
	s.Record([]traces.Span{
		span(tid, "0000000000000001", "", now.Add(-time.Minute), 5000, 0, false),
		span(tid, "0000000000000002", "0000000000000001", now.Add(-time.Minute+time.Second), 2000, 0.02, false),
		span(tid, "0000000000000003", "0000000000000001", now.Add(-time.Minute+2*time.Second), 500, 0, true),
	})
	waitWritten(t, s, 3)
	if s.Dropped() != 0 {
		t.Fatalf("dropped %d", s.Dropped())
	}
	got, truncated, err := s.Get(ctx, tid)
	if err != nil || truncated || len(got) != 3 {
		t.Fatalf("%v %v %d", err, truncated, len(got))
	}
	if got[1].ParentSpanID != "0000000000000001" || got[1].CostUSD != 0.02 || !got[2].IsError || got[0].Attributes["tide.agent_id"] != "assistant" {
		t.Fatalf("%+v", got)
	}
	page, more, err := s.List(ctx, traces.Filter{SinceNs: now.Add(-time.Hour).UnixNano(), Limit: 10})
	if err != nil || more || len(page) != 1 {
		t.Fatalf("%v %v %d", err, more, len(page))
	}
	if p := page[0]; p.Spans != 3 || p.Errors != 1 || p.CostUSD != 0.02 || p.AppID != "support" || p.EndNs-p.StartNs != int64(5*time.Second) {
		t.Fatalf("%+v", p)
	}
}

func TestStore_AnApplicationsTurnIsKeptBesideTheCallsItMadeAsItsUser(t *testing.T) {
	now := time.Now().UTC()
	s, ctx := newStore(t, now)
	tid, turn := trace(0), "0000000000000001"
	call := traces.FromUsage(db.UsageEvent{CallID: "00000000000000a1", UserID: "customer", Model: "m", At: now, TraceID: &tid, ParentSpanID: &turn})
	s.Record([]traces.Span{call})
	waitWritten(t, s, 1)

	report := span(tid, "0000000000000002", turn, now.Add(-30*time.Second), 2, 0, false)
	report.Name, report.OwnerID = "tool report_problem", "app-key"
	report.Attributes = map[string]any{"tide.report.summary": "a hotel cannot be added", "tide.report.severity": "high"}
	root := span(tid, turn, "", now.Add(-time.Minute), 5000, 0, false)
	root.OwnerID = "app-key"
	s.Record([]traces.Span{root, report})
	waitWritten(t, s, 3)

	stranger := span(tid, "0000000000000003", turn, now, 1, 0, false)
	stranger.OwnerID = "stranger"
	s.Record([]traces.Span{stranger})
	waitWritten(t, s, 4)

	if got, _, err := s.Get(ctx, tid); err != nil || len(got) != 3 {
		t.Fatalf("the trace holds %d spans, want the turn, its report and its model call: %+v %v", len(got), got, err)
	}
	if owner, _, _, _, err := s.TraceOwner(ctx, tid); err != nil || owner != "app-key" {
		t.Errorf("the trace belongs to %q, %v", owner, err)
	}
	causes, _, err := s.Failures(ctx, now.Add(-time.Hour).UnixNano(), now.Add(time.Hour).UnixNano(), 100)
	if err != nil || len(causes) != 1 || causes[0].Kind != "reported" || causes[0].Message != "a hotel cannot be added" {
		t.Errorf("the failures view shows %+v %v", causes, err)
	}
}

func TestStore_TheListPagesNewestFirstAndFilters(t *testing.T) {
	now := time.Now().UTC()
	s, ctx := newStore(t, now)
	var batch []traces.Span
	for i := 0; i < 7; i++ {
		sp := span(trace(i), "0000000000000001", "", now.Add(-time.Duration(10-i)*time.Minute), 1000, 0, i == 3)
		if i == 5 {
			sp.AppID = "billing"
		}
		batch = append(batch, sp)
	}
	s.Record(batch)
	waitWritten(t, s, 7)
	since := now.Add(-time.Hour).UnixNano()
	var all []string
	f := traces.Filter{SinceNs: since, Limit: 3}
	for {
		page, more, err := s.List(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range page {
			all = append(all, p.TraceID)
		}
		if !more {
			break
		}
		last := page[len(page)-1]
		f.BeforeNs, f.BeforeID = last.StartNs, last.TraceID
	}
	if len(all) != 7 || all[0] != trace(6) || all[6] != trace(0) {
		t.Fatalf("pages gave %v", all)
	}
	errs, _, _ := s.List(ctx, traces.Filter{SinceNs: since, Limit: 10, ErrorsOnly: true})
	if len(errs) != 1 || errs[0].TraceID != trace(3) {
		t.Fatalf("errors only: %+v", errs)
	}
	app, _, _ := s.List(ctx, traces.Filter{SinceNs: since, Limit: 10, AppID: "billing"})
	if len(app) != 1 || app[0].TraceID != trace(5) {
		t.Fatalf("app filter: %+v", app)
	}
}

func TestStore_SpansOutsideTheRetentionWindowAreDroppedAndOldOnesExpire(t *testing.T) {
	now := time.Now().UTC()
	s, ctx := newStore(t, now)
	s.Record([]traces.Span{
		span(trace(0), "0000000000000001", "", now.AddDate(0, 0, -30), 10, 0, false),
		span(trace(1), "0000000000000001", "", now.Add(48*time.Hour), 10, 0, false),
	})
	if s.Dropped() != 2 {
		t.Fatalf("dropped %d, want the two spans outside the window", s.Dropped())
	}
	s.Record([]traces.Span{span(trace(2), "0000000000000001", "", now.AddDate(0, 0, -6).Add(-12*time.Hour), 10, 0, false)})
	waitWritten(t, s, 3)
	if got, _, _ := s.Get(ctx, trace(2)); len(got) != 1 {
		t.Fatal("a span inside the retention was not stored")
	}
	later := traces.NewStore(s.Pool(), traces.Options{RetentionDays: 7, Now: func() time.Time { return now.AddDate(0, 0, 2) }})
	defer later.Shutdown()
	later.KeepOnce(ctx)
	if got, _, _ := s.Get(ctx, trace(2)); len(got) != 0 {
		t.Fatal("a span past the retention is still stored")
	}
}

func TestStore_ARetentionOfZeroKeepsTracesForever(t *testing.T) {
	now := time.Now().UTC()
	pool, ctx := dbtest.Open(t)
	s := traces.NewStore(pool, traces.Options{RetentionDays: 0, Workers: 1, BatchSize: 50, Now: func() time.Time { return now }})
	t.Cleanup(s.Shutdown)
	s.KeepOnce(ctx)
	if !s.KeptForever() {
		t.Fatal("a retention of 0 does not keep traces forever")
	}
	s.Record([]traces.Span{span(trace(5), "0000000000000001", "", now.AddDate(0, 0, -6), 10, 0, false)})
	waitWritten(t, s, 1)
	years := traces.NewStore(pool, traces.Options{RetentionDays: 0, Now: func() time.Time { return now.AddDate(3, 0, 0) }})
	defer years.Shutdown()
	years.KeepOnce(ctx)
	if got, _, _ := s.Get(ctx, trace(5)); len(got) != 1 {
		t.Fatal("a trace kept forever was deleted three years later")
	}
}

// A team marks what it handled: a failure cause is resolved with a note, comes back as regressed when it fails again,
// can be archived, and reopened.
func TestStore_AFailureCauseIsResolvedRegressesArchivedAndReopened(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, ctx := newStore(t, now)
	failed := func(trace string, at time.Time) traces.Span {
		sp := span(trace, "t1", "", at, 5, 0, true)
		sp.Name, sp.StatusMessage = "tool search_entities", "The action could not be completed."
		return sp
	}
	s.Record([]traces.Span{failed(trace(1), now.Add(-time.Hour)), failed(trace(2), now.Add(-30*time.Minute))})
	waitWritten(t, s, 2)
	cause := func() traces.Cause {
		t.Helper()
		causes, _, err := s.Failures(ctx, now.Add(-24*time.Hour).UnixNano(), now.Add(time.Hour).UnixNano(), 1000)
		if err != nil || len(causes) != 1 {
			t.Fatalf("one cause: %v %+v", err, causes)
		}
		return causes[0]
	}
	c := cause()
	if c.Status != traces.FailureOpen {
		t.Fatalf("a cause nobody handled is open: %q", c.Status)
	}

	st, err := s.SetFailureState(ctx, c.Kind, c.Step, c.Code, c.Message, traces.FailureResolved, "fixed by #2133", "https://github.com/acme/app/pull/2133", "paul")
	if err != nil || st.ChangedNs != now.UnixNano() {
		t.Fatalf("resolve: %v %+v", err, st)
	}
	if c = cause(); c.Status != traces.FailureResolved || c.StatusNote != "fixed by #2133" || c.StatusBy != "paul" || c.SinceStatus != 0 {
		t.Fatalf("resolved with its note and author, no failure since: %+v", c)
	}

	s.Record([]traces.Span{failed(trace(3), now.Add(time.Minute))})
	waitWritten(t, s, 3)
	if c = cause(); c.Status != traces.FailureRegressed || c.SinceStatus != 1 {
		t.Fatalf("a resolved cause that fails again is regressed, with the failures since: %+v", c)
	}

	if _, err := s.SetFailureState(ctx, c.Kind, c.Step, c.Code, c.Message, traces.FailureArchived, "", "", "paul"); err != nil {
		t.Fatal(err)
	}
	if c = cause(); c.Status != traces.FailureArchived {
		t.Fatalf("archived: %+v", c)
	}
	if _, err := s.SetFailureState(ctx, c.Kind, c.Step, c.Code, c.Message, traces.FailureOpen, "", "", "paul"); err != nil {
		t.Fatal(err)
	}
	if c = cause(); c.Status != traces.FailureOpen || c.StatusNs != 0 {
		t.Fatalf("reopened: %+v", c)
	}
	if _, err := s.SetFailureState(ctx, c.Kind, c.Step, c.Code, c.Message, "done", "", "", "paul"); !errors.Is(err, traces.ErrBadFailureState) {
		t.Fatalf("an unknown status is refused: %v", err)
	}
}

// A fix that holds is verified: the cause keeps its fix link and its history, shows how often it failed a day before
// and after, the failures the fix avoided, and stays listed once its failures leave the window.
func TestStore_AFixThatHoldsIsVerifiedWithItsRateBeforeAndAfter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, ctx := newStore(t, now)
	failed := func(trace string, at time.Time) traces.Span {
		sp := span(trace, "t1", "", at, 5, 0, true)
		sp.Name, sp.StatusMessage = "tool find_order", "No order with this number."
		return sp
	}
	s.Record([]traces.Span{failed(trace(1), now.Add(-20*time.Hour)), failed(trace(2), now.Add(-10*time.Hour)), failed(trace(3), now.Add(-2*time.Hour))})
	waitWritten(t, s, 3)
	causes, _, err := s.Failures(ctx, now.Add(-24*time.Hour).UnixNano(), now.Add(time.Hour).UnixNano(), 1000)
	if err != nil || len(causes) != 1 {
		t.Fatalf("one cause: %v %+v", err, causes)
	}
	c := causes[0]
	if _, err := s.SetFailureState(ctx, c.Kind, c.Step, c.Code, c.Message, traces.FailureResolved, "lookup by email too", "https://github.com/acme/app/pull/12", "paul"); err != nil {
		t.Fatal(err)
	}

	read := func(at time.Time, window time.Duration) []traces.Cause {
		t.Helper()
		later := traces.NewStore(s.Pool(), traces.Options{RetentionDays: 7, VerifyAfter: 3 * 24 * time.Hour, Now: func() time.Time { return at }})
		defer later.Shutdown()
		got, _, err := later.Failures(ctx, at.Add(-window).UnixNano(), at.UnixNano(), 1000)
		if err != nil || len(got) != 1 {
			t.Fatalf("one cause: %v %+v", err, got)
		}
		return got
	}
	got := read(now.Add(24*time.Hour), 7*24*time.Hour)
	if c := got[0]; c.Status != traces.FailureResolved || c.Verified || c.StatusFix != "https://github.com/acme/app/pull/12" {
		t.Fatalf("one day after the fix it is resolved, not yet verified: %+v", c)
	}
	got = read(now.Add(4*24*time.Hour), 7*24*time.Hour)
	c = got[0]
	if !c.Verified || c.RateBefore != 3 || c.RateAfter != 0 || c.Avoided != 12 || len(c.History) != 1 || c.History[0].Fix == "" {
		t.Fatalf("four days without a failure: verified, 3 a day before, none after, 12 avoided: %+v", c)
	}
	if sum := traces.SummarizeFailures(got); sum.Verified != 1 || sum.Open != 0 || sum.Avoided != 12 {
		t.Fatalf("summary: %+v", sum)
	}
	got = read(now.Add(4*24*time.Hour), 24*time.Hour)
	if c := got[0]; c.Count != 0 || !c.Verified || c.Step != "find_order" {
		t.Fatalf("a fix that holds stays listed when its failures left the window: %+v", c)
	}
}
