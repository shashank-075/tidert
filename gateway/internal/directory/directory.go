package directory

import (
	"context"
	"hash/maphash"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/db"
)

const (
	rewriteAfter      = 5 * time.Minute
	maxPending        = 262_144
	dirShardCount     = 256
	maxPendingPerPart = maxPending / dirShardCount
	dirFlushChunk     = 8192
)

var dirSeed = maphash.MakeSeed()

type entry struct {
	email, name string
	seen        time.Time
}

type dirShard struct {
	mu       sync.RWMutex
	pending  map[string]entry
	lastSent map[string]time.Time
}

type Directory struct {
	pool     *db.Pool
	shards   [dirShardCount]dirShard
	interval time.Duration
	done     chan struct{}
}

func New(pool *db.Pool) *Directory {
	d := &Directory{pool: pool, interval: 5 * time.Second}
	for i := range d.shards {
		d.shards[i].pending = make(map[string]entry)
		d.shards[i].lastSent = make(map[string]time.Time)
	}
	return d
}

func (d *Directory) shard(userID string) *dirShard {
	return &d.shards[maphash.String(dirSeed, userID)&(dirShardCount-1)]
}

func (d *Directory) Saw(userID, email, name string) {
	if d == nil || userID == "" {
		return
	}
	now := time.Now()
	sh := d.shard(userID)

	sh.mu.RLock()
	last, seen := sh.lastSent[userID]
	prev, hasPending := sh.pending[userID]
	sh.mu.RUnlock()
	if seen && now.Sub(last) < rewriteAfter && (!hasPending || (prev.email == email && prev.name == name)) {
		return
	}
	if hasPending && prev.email == email && prev.name == name {
		return
	}

	sh.mu.Lock()
	if last, ok := sh.lastSent[userID]; ok && now.Sub(last) < rewriteAfter {
		if prev, ok := sh.pending[userID]; !ok || (prev.email == email && prev.name == name) {
			sh.mu.Unlock()
			return
		}
	}
	if len(sh.pending) < maxPendingPerPart {
		sh.pending[userID] = entry{email: email, name: name, seen: now}
	}
	sh.mu.Unlock()
}

func (d *Directory) Start(ctx context.Context) {
	d.done = make(chan struct{})
	go func() {
		defer close(d.done)
		t := time.NewTicker(d.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := d.Flush(ctx); err != nil {
					log.Warn().Err(err).Msg("directory: flush failed")
				}
			}
		}
	}()
}

func (d *Directory) Stop(ctx context.Context) error {
	if d == nil {
		return nil
	}
	if d.done != nil {
		select {
		case <-d.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.Flush(ctx)
}

type pendingUser struct {
	id string
	entry
}

func (d *Directory) Flush(ctx context.Context) error {
	if d == nil || d.pool == nil {
		return nil
	}
	now := time.Now()
	var batch []pendingUser
	for i := range d.shards {
		sh := &d.shards[i]
		sh.mu.Lock()
		if len(sh.pending) > 0 {
			for id, e := range sh.pending {
				batch = append(batch, pendingUser{id: id, entry: e})
				sh.lastSent[id] = now
			}
			sh.pending = make(map[string]entry)
		}
		for id, at := range sh.lastSent {
			if now.Sub(at) > rewriteAfter {
				delete(sh.lastSent, id)
			}
		}
		sh.mu.Unlock()
	}
	if len(batch) == 0 {
		return nil
	}
	for start := 0; start < len(batch); start += dirFlushChunk {
		end := min(start+dirFlushChunk, len(batch))
		chunk := batch[start:end]
		ids := make([]string, len(chunk))
		emails := make([]string, len(chunk))
		names := make([]string, len(chunk))
		seen := make([]time.Time, len(chunk))
		for i, u := range chunk {
			ids[i], emails[i], names[i], seen[i] = u.id, u.email, u.name, u.seen
		}
		_, err := d.pool.Exec(ctx, `
			INSERT INTO gateway_users (user_id, email, name, first_seen_at, last_seen_at)
			SELECT u, NULLIF(e, ''), NULLIF(n, ''), s, s
			FROM UNNEST($1::text[], $2::text[], $3::text[], $4::timestamptz[]) AS x(u, e, n, s)
			ON CONFLICT (user_id) DO UPDATE SET
				email = COALESCE(EXCLUDED.email, gateway_users.email),
				name = COALESCE(EXCLUDED.name, gateway_users.name),
				last_seen_at = GREATEST(gateway_users.last_seen_at, EXCLUDED.last_seen_at)
		`, ids, emails, names, seen)
		if err != nil {
			for _, u := range batch[start:] {
				sh := d.shard(u.id)
				sh.mu.Lock()
				if _, newer := sh.pending[u.id]; !newer && len(sh.pending) < maxPendingPerPart {
					sh.pending[u.id] = u.entry
				}
				delete(sh.lastSent, u.id)
				sh.mu.Unlock()
			}
			return err
		}
	}
	return nil
}
