package quota

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

const DefaultSessionIdleSecs = 300

type openSession struct {
	inflight int
	lastEnd  time.Time
	idle     time.Duration
}

func (s *openSession) openUntil(now time.Time, heartbeat time.Duration) time.Time {
	if s.inflight > 0 {
		return now.Add(heartbeat)
	}
	return s.lastEnd.Add(s.idle)
}

func (s *openSession) open(now time.Time) bool {
	return s.inflight > 0 || (!s.lastEnd.IsZero() && now.Sub(s.lastEnd) <= s.idle)
}

func (d *Definition) SessionIdle() time.Duration {
	if d.SessionIdleSecs != nil && *d.SessionIdleSecs > 0 {
		return time.Duration(*d.SessionIdleSecs) * time.Second
	}
	return DefaultSessionIdleSecs * time.Second
}

func newInstanceID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (e *Engine) openSession(userID, sid string, limit int, idle time.Duration, now time.Time) (func(served bool), *BlockInfo) {
	if !e.sessionsUsed.Load() {
		e.sessionsUsed.Store(true)
	}
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	mine := sh.sessions[userID]
	if mine == nil {
		mine = make(map[string]*openSession, limit+1)
		sh.sessions[userID] = mine
	}
	s, known := mine[sid]
	_, elsewhere := sh.peerSessions[userID][sid]
	if !(known && s.open(now)) && !(elsewhere && sh.peerSessions[userID][sid].After(now)) {
		open := 0
		freesAt := now.Add(idle)
		for _, o := range mine {
			if o.open(now) {
				open++
				if o.inflight == 0 && o.lastEnd.Add(o.idle).Before(freesAt) {
					freesAt = o.lastEnd.Add(o.idle)
				}
			}
		}
		for peerSID, until := range sh.peerSessions[userID] {
			if o, ok := mine[peerSID]; ok && o.open(now) {
				continue
			}
			if until.After(now) {
				open++
				if until.Before(freesAt) {
					freesAt = until
				}
			}
		}
		if open >= limit {
			return nil, &BlockInfo{
				UserID:       userID,
				BlockedUntil: freesAt,
				Reason:       "concurrent_sessions_exceeded",
				Metric:       "concurrent_sessions",
				Window:       "open",
				Limit:        float64(limit),
				Actual:       float64(open),
			}
		}
	}
	if !known {
		s = &openSession{}
		mine[sid] = s
	}
	s.inflight++
	s.idle = idle
	return func(served bool) {
		sh.mu.Lock()
		defer sh.mu.Unlock()
		s.inflight--
		if served {
			s.lastEnd = time.Now().UTC()
			return
		}
		if s.inflight == 0 && s.lastEnd.IsZero() {
			delete(mine, sid)
		}
	}, nil
}

func (e *Engine) pruneSessions(now time.Time) {
	for _, sh := range e.shards {
		sh.mu.Lock()
		for uid, m := range sh.sessions {
			for sid, s := range m {
				if !s.open(now) && s.inflight == 0 {
					delete(m, sid)
				}
			}
			if len(m) == 0 {
				delete(sh.sessions, uid)
			}
		}
		for uid, m := range sh.peerSessions {
			for sid, until := range m {
				if !until.After(now) {
					delete(m, sid)
				}
			}
			if len(m) == 0 {
				delete(sh.peerSessions, uid)
			}
		}
		sh.mu.Unlock()
	}
}

func (e *Engine) sessionSyncLoop(ctx context.Context) {
	t := time.NewTicker(e.flushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.stop:
			return
		case <-t.C:
			if !e.sessionsUsed.Load() || e.pool == nil {
				continue
			}
			if err := e.syncSessions(ctx); err != nil {
				log.Warn().Err(err).Msg("quota: sharing open conversations with the other instances failed")
			}
		}
	}
}

type sharedSession struct {
	userID, sid string
	until       time.Time
}

func (e *Engine) syncSessions(ctx context.Context) error {
	now := time.Now().UTC()
	heartbeat := 3 * e.flushInterval
	var mine []sharedSession
	for _, sh := range e.shards {
		sh.mu.RLock()
		for uid, m := range sh.sessions {
			for sid, s := range m {
				if s.open(now) {
					mine = append(mine, sharedSession{uid, sid, s.openUntil(now, heartbeat)})
				}
			}
		}
		sh.mu.RUnlock()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	const chunk = 500
	for start := 0; start < len(mine); start += chunk {
		part := mine[start:min(start+chunk, len(mine))]
		var q strings.Builder
		q.WriteString("INSERT INTO gateway_open_sessions (user_id, session_id, instance_id, open_until_ns) VALUES ")
		args := make([]any, 0, 4*len(part))
		for i, s := range part {
			if i > 0 {
				q.WriteString(", ")
			}
			n := len(args)
			fmt.Fprintf(&q, "($%d, $%d, $%d, $%d)", n+1, n+2, n+3, n+4)
			args = append(args, s.userID, s.sid, e.instanceID, s.until.UnixNano())
		}
		q.WriteString(" ON CONFLICT (user_id, session_id, instance_id) DO UPDATE SET open_until_ns = EXCLUDED.open_until_ns")
		if _, err := e.pool.Exec(ctx, q.String(), args...); err != nil {
			return err
		}
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM gateway_open_sessions WHERE open_until_ns <= $1`, now.UnixNano()); err != nil {
		return err
	}
	rows, err := e.pool.Query(ctx, `
		SELECT user_id, session_id, MAX(open_until_ns)
		FROM gateway_open_sessions
		WHERE instance_id <> $1 AND open_until_ns > $2
		GROUP BY user_id, session_id
	`, e.instanceID, now.UnixNano())
	if err != nil {
		return err
	}
	defer rows.Close()
	peers := make(map[*shard]map[string]map[string]time.Time)
	for rows.Next() {
		var uid, sid string
		var until int64
		if err := rows.Scan(&uid, &sid, &until); err != nil {
			return err
		}
		sh := e.shard(uid)
		if peers[sh] == nil {
			peers[sh] = make(map[string]map[string]time.Time)
		}
		if peers[sh][uid] == nil {
			peers[sh][uid] = make(map[string]time.Time)
		}
		peers[sh][uid][sid] = time.Unix(0, until).UTC()
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, sh := range e.shards {
		next := peers[sh]
		if next == nil {
			next = make(map[string]map[string]time.Time)
		}
		sh.mu.Lock()
		sh.peerSessions = next
		sh.mu.Unlock()
	}
	return nil
}
