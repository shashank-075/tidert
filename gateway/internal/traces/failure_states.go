package traces

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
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

// FailureState is what a team decided about one cause.
type FailureState struct {
	Status    string `json:"status"`
	Note      string `json:"note,omitempty"`
	ChangedBy string `json:"changed_by,omitempty"`
	ChangedNs int64  `json:"changed_ns,omitempty"`
}

// CauseKey identifies a cause of Failures across windows and restarts.
func CauseKey(kind, step, code, message string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{kind, step, code, message}, "\x1f")))
	return hex.EncodeToString(sum[:16])
}

// SetFailureState records a decision about a cause. Open removes it, so the
// cause reads as it does before anyone decided anything.
func (s *Store) SetFailureState(ctx context.Context, kind, step, code, message, status, note, by string) (FailureState, error) {
	if kind == "" || step == "" {
		return FailureState{}, ErrBadFailureState
	}
	key := CauseKey(kind, step, code, message)
	switch status {
	case FailureOpen:
		_, err := s.pool.Exec(ctx, `DELETE FROM gateway_failure_states WHERE cause_key = $1`, key)
		return FailureState{Status: FailureOpen}, err
	case FailureResolved, FailureArchived:
	default:
		return FailureState{}, ErrBadFailureState
	}
	st := FailureState{Status: status, Note: strings.TrimSpace(note), ChangedBy: by, ChangedNs: s.opt.Now().UnixNano()}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_failure_states (cause_key, kind, step, code, message, status, note, changed_by, changed_ns)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (cause_key) DO UPDATE SET status = excluded.status, note = excluded.note, changed_by = excluded.changed_by, changed_ns = excluded.changed_ns`,
		key, kind, step, code, message, st.Status, st.Note, st.ChangedBy, st.ChangedNs)
	return st, err
}

func (s *Store) failureStates(ctx context.Context) (map[string]FailureState, error) {
	rows, err := s.pool.Query(ctx, `SELECT cause_key, status, note, changed_by, changed_ns FROM gateway_failure_states`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]FailureState{}
	for rows.Next() {
		var key string
		var st FailureState
		if err := rows.Scan(&key, &st.Status, &st.Note, &st.ChangedBy, &st.ChangedNs); err != nil {
			return nil, err
		}
		out[key] = st
	}
	return out, rows.Err()
}

// applyStates sets each cause's status and how often it failed since that
// status was decided. A resolved cause that failed since reads as regressed.
func applyStates(causes []Cause, states map[string]FailureState) {
	for i := range causes {
		c := &causes[i]
		c.Status = FailureOpen
		st, ok := states[CauseKey(c.Kind, c.Step, c.Code, c.Message)]
		if !ok {
			continue
		}
		c.Status, c.StatusNote, c.StatusBy, c.StatusNs = st.Status, st.Note, st.ChangedBy, st.ChangedNs
		for _, ns := range c.starts {
			if ns > st.ChangedNs {
				c.SinceStatus++
			}
		}
		if st.Status == FailureResolved && c.SinceStatus > 0 {
			c.Status = FailureRegressed
		}
	}
}
