package traces

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Statuses of a failure cause. Open has no stored row; regressed is never
// stored: it is a resolved cause that failed again after it was resolved.
const (
	FailureOpen      = "open"
	FailureResolved  = "resolved"
	FailureArchived  = "archived"
	FailureRegressed = "regressed"
)

// ErrBadFailureState is returned for an unknown status or an empty cause.
var ErrBadFailureState = errors.New("traces: unknown failure status or empty cause")

// FailureState is what a team decided about one cause, and the fix it linked (a pull request, a commit).
type FailureState struct {
	Status    string `json:"status"`
	Note      string `json:"note,omitempty"`
	Fix       string `json:"fix,omitempty"`
	ChangedBy string `json:"changed_by,omitempty"`
	ChangedNs int64  `json:"changed_ns,omitempty"`
}

// FailureEvent is one decision in the history of a cause.
type FailureEvent struct {
	Status    string `json:"status"`
	Note      string `json:"note,omitempty"`
	Fix       string `json:"fix,omitempty"`
	ChangedBy string `json:"changed_by"`
	ChangedNs int64  `json:"changed_ns"`
}

type causeState struct {
	FailureState
	kind, step, code, message string
	history                   []FailureEvent
}

// FailureSummary is where a team stands on its failures: what is open, what came back, what is fixed and waits to
// be confirmed, what is confirmed fixed, and the failures the fixes avoided at the rate the causes had before.
type FailureSummary struct {
	Open      int `json:"open"`
	Regressed int `json:"regressed"`
	Watching  int `json:"watching"`
	Verified  int `json:"verified"`
	Archived  int `json:"archived"`
	Avoided   int `json:"avoided"`
}

// CauseKey identifies a cause of Failures across windows and restarts.
func CauseKey(kind, step, code, message string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{kind, step, code, message}, "\x1f")))
	return hex.EncodeToString(sum[:16])
}

// SetFailureState records a decision about a cause, with the fix it links, and keeps it in the cause's history. Open
// removes the current decision, so the cause reads as it does before anyone decided anything; the history stays.
func (s *Store) SetFailureState(ctx context.Context, kind, step, code, message, status, note, fix, by string) (FailureState, error) {
	if kind == "" || step == "" {
		return FailureState{}, ErrBadFailureState
	}
	switch status {
	case FailureOpen, FailureResolved, FailureArchived:
	default:
		return FailureState{}, ErrBadFailureState
	}
	key := CauseKey(kind, step, code, message)
	st := FailureState{Status: status, Note: strings.TrimSpace(note), Fix: strings.TrimSpace(fix), ChangedBy: by, ChangedNs: s.opt.Now().UnixNano()}
	if status == FailureOpen {
		if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_failure_states WHERE cause_key = $1`, key); err != nil {
			return FailureState{}, err
		}
	} else if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_failure_states (cause_key, kind, step, code, message, status, note, fix_ref, changed_by, changed_ns)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (cause_key) DO UPDATE SET status = excluded.status, note = excluded.note, fix_ref = excluded.fix_ref, changed_by = excluded.changed_by, changed_ns = excluded.changed_ns`,
		key, kind, step, code, message, st.Status, st.Note, st.Fix, st.ChangedBy, st.ChangedNs); err != nil {
		return FailureState{}, err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_failure_events (cause_key, status, note, fix_ref, changed_by, changed_ns) VALUES ($1, $2, $3, $4, $5, $6)`,
		key, st.Status, st.Note, st.Fix, st.ChangedBy, st.ChangedNs)
	if status == FailureOpen {
		return FailureState{Status: FailureOpen}, err
	}
	return st, err
}

func (s *Store) failureStates(ctx context.Context) (map[string]*causeState, error) {
	rows, err := s.pool.Query(ctx, `SELECT cause_key, kind, step, code, message, status, note, fix_ref, changed_by, changed_ns FROM gateway_failure_states`)
	if err != nil {
		return nil, err
	}
	out := map[string]*causeState{}
	for rows.Next() {
		var key string
		st := &causeState{}
		if err := rows.Scan(&key, &st.kind, &st.step, &st.code, &st.message, &st.Status, &st.Note, &st.Fix, &st.ChangedBy, &st.ChangedNs); err != nil {
			rows.Close()
			return nil, err
		}
		out[key] = st
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	events, err := s.pool.Query(ctx, `SELECT cause_key, status, note, fix_ref, changed_by, changed_ns FROM gateway_failure_events ORDER BY changed_ns`)
	if err != nil {
		return nil, err
	}
	defer events.Close()
	for events.Next() {
		var key string
		var ev FailureEvent
		if err := events.Scan(&key, &ev.Status, &ev.Note, &ev.Fix, &ev.ChangedBy, &ev.ChangedNs); err != nil {
			return nil, err
		}
		st := out[key]
		if st == nil {
			st = &causeState{FailureState: FailureState{Status: FailureOpen}}
			out[key] = st
		}
		st.history = append(st.history, ev)
	}
	return out, events.Err()
}

const day = float64(24 * time.Hour)

// applyStates sets each cause's status, the fix linked to it, its history, how often it failed since the decision,
// and, for a resolved cause, its rate before and after the fix. A resolved cause that failed since reads as
// regressed; one that has not failed for verifyAfter is verified. A resolved or archived cause with no failure in the
// window is listed too, so a fix that holds stays visible.
func applyStates(causes []Cause, states map[string]*causeState, sinceNs, nowNs int64, verifyAfter time.Duration) []Cause {
	seen := map[string]bool{}
	for i := range causes {
		key := CauseKey(causes[i].Kind, causes[i].Step, causes[i].Code, causes[i].Message)
		seen[key] = true
		applyState(&causes[i], states[key], sinceNs, nowNs, verifyAfter)
	}
	for key, st := range states {
		if seen[key] || st.kind == "" || (st.Status != FailureResolved && st.Status != FailureArchived) {
			continue
		}
		c := Cause{Kind: st.kind, Step: st.step, Code: st.code, Message: st.message, PerDay: map[string]int{}, Recent: []string{}}
		applyState(&c, st, sinceNs, nowNs, verifyAfter)
		causes = append(causes, c)
	}
	return causes
}

func applyState(c *Cause, st *causeState, sinceNs, nowNs int64, verifyAfter time.Duration) {
	c.Status = FailureOpen
	if st == nil {
		return
	}
	c.History = st.history
	if st.Status == FailureOpen || st.ChangedNs == 0 {
		return
	}
	c.Status, c.StatusNote, c.StatusFix, c.StatusBy, c.StatusNs = st.Status, st.Note, st.Fix, st.ChangedBy, st.ChangedNs
	before := 0
	for _, ns := range c.starts {
		if ns > st.ChangedNs {
			c.SinceStatus++
		} else {
			before++
		}
	}
	if st.Status != FailureResolved {
		return
	}
	if c.SinceStatus > 0 {
		c.Status = FailureRegressed
	}
	from := max(sinceNs, c.FirstNs)
	if before == 0 {
		from = st.ChangedNs
	}
	c.RateBefore = float64(before) / max(float64(st.ChangedNs-from)/day, 1)
	after := float64(nowNs-st.ChangedNs) / day
	c.RateAfter = float64(c.SinceStatus) / max(after, 1)
	c.Avoided = max(int(c.RateBefore*after+0.5)-c.SinceStatus, 0)
	c.Verified = c.SinceStatus == 0 && time.Duration(nowNs-st.ChangedNs) >= verifyAfter
	if c.Verified {
		c.VerifiedNs = st.ChangedNs + int64(verifyAfter)
	}
}

// SummarizeFailures counts where the causes stand.
func SummarizeFailures(causes []Cause) FailureSummary {
	var s FailureSummary
	for _, c := range causes {
		switch {
		case c.Status == FailureRegressed:
			s.Regressed++
		case c.Status == FailureArchived:
			s.Archived++
		case c.Status == FailureResolved && c.Verified:
			s.Verified++
		case c.Status == FailureResolved:
			s.Watching++
		default:
			s.Open++
		}
		if c.Status == FailureResolved {
			s.Avoided += c.Avoided
		}
	}
	return s
}
