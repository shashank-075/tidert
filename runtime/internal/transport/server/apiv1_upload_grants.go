package server

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"gorm.io/gorm/clause"
)

const (
	v1UploadGrantTTL = 24 * time.Hour
	v1UploadGrantMax = 200_000
)

type v1UploadGrants struct {
	mu   sync.Mutex
	byID map[string]time.Time
}

func (g *v1UploadGrants) key(owner, hash string) string { return owner + "\x00" + hash }

func (g *v1UploadGrants) grant(hash string, owners ...string) {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byID == nil {
		g.byID = map[string]time.Time{}
	}
	if len(g.byID) >= v1UploadGrantMax {
		for k, at := range g.byID {
			if now.Sub(at) > v1UploadGrantTTL {
				delete(g.byID, k)
			}
		}
		if len(g.byID) >= v1UploadGrantMax {
			for k := range g.byID {
				delete(g.byID, k)
				if len(g.byID) < v1UploadGrantMax*9/10 {
					break
				}
			}
		}
	}
	for _, o := range owners {
		if o != "" {
			g.byID[g.key(o, hash)] = now
		}
	}
}

func (g *v1UploadGrants) allowed(hash string, owners ...string) bool {
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, o := range owners {
		if o == "" {
			continue
		}
		if at, ok := g.byID[g.key(o, hash)]; ok && now.Sub(at) <= v1UploadGrantTTL {
			return true
		}
	}
	return false
}

// v1UploadOwners names the grants a principal records when it uploads and
// checks when it uses a file: the caller, and for a project's own server key
// the project, whose server acts for all its users. A token held by an end user
// neither grants nor uses its project's uploads.
func v1UploadOwners(p *v1Principal) []string {
	if p == nil {
		return []string{"anonymous"}
	}
	var out []string
	if c := v1Caller(p); c != "" {
		out = append(out, "caller:"+c)
	}
	if p.Kind == v1Project && p.Project != nil {
		if !p.ClientToken {
			out = append(out, "project:"+p.Project.ID)
		}
	}
	if len(out) == 0 {
		out = append(out, "anonymous")
	}
	return out
}

func (d *Daemon) v1GrantUpload(ctx context.Context, hash string, owners ...string) {
	d.v1Uploads.grant(hash, owners...)
	if d.gdb == nil {
		return
	}
	now := time.Now().UTC()
	var rows []models.PublicUploadGrant
	for _, o := range owners {
		if o != "" {
			rows = append(rows, models.PublicUploadGrant{Owner: o, Hash: hash, GrantedAt: now})
		}
	}
	if len(rows) == 0 {
		return
	}
	d.v1GrantOnce.Do(func() {
		d.v1GrantQueue = make(chan []models.PublicUploadGrant, 4096)
		safego.Go("server.v1StoreGrants", d.v1StoreGrants)
	})
	d.v1GrantWrites.Add(1)
	select {
	case d.v1GrantQueue <- rows:
	default:
		d.v1WriteGrants(rows)
		d.v1GrantWrites.Done()
	}
}

func (d *Daemon) v1StoreGrants() {
	for rows := range d.v1GrantQueue {
		batch, n := rows, 1
	more:
		for len(batch) < 500 {
			select {
			case next := <-d.v1GrantQueue:
				batch = append(batch, next...)
				n++
			default:
				break more
			}
		}
		safego.Run("server.v1WriteGrants", func() { d.v1WriteGrants(batch) })
		for range n {
			d.v1GrantWrites.Done()
		}
	}
}

func (d *Daemon) v1WriteGrants(rows []models.PublicUploadGrant) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db := d.gdb.WithContext(ctx)
	seen := make(map[[2]string]int, len(rows))
	unique := rows[:0:0]
	for _, r := range rows {
		k := [2]string{r.Owner, r.Hash}
		if i, ok := seen[k]; ok {
			unique[i] = r
			continue
		}
		seen[k] = len(unique)
		unique = append(unique, r)
	}
	if err := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "owner"}, {Name: "hash"}},
		DoUpdates: clause.AssignmentColumns([]string{"granted_at"}),
	}).Create(&unique).Error; err != nil {
		slog.Warn("api v1: upload grants not stored, they last until the runtime restarts", "rows", len(unique), "err", err.Error())
		return
	}
	if rand.IntN(200) == 0 {
		db.Where("granted_at < ?", time.Now().UTC().Add(-v1UploadGrantTTL)).Delete(&models.PublicUploadGrant{})
	}
}

func (d *Daemon) v1UploadAllowed(ctx context.Context, hash string, owners ...string) bool {
	if d.v1Uploads.allowed(hash, owners...) {
		return true
	}
	if d.gdb == nil {
		return false
	}
	var named []string
	for _, o := range owners {
		if o != "" {
			named = append(named, o)
		}
	}
	if len(named) == 0 {
		return false
	}
	var n int64
	err := d.gdb.WithContext(ctx).Model(&models.PublicUploadGrant{}).
		Where("hash = ? AND owner IN ? AND granted_at > ?", hash, named, time.Now().UTC().Add(-v1UploadGrantTTL)).
		Count(&n).Error
	return err == nil && n > 0
}
