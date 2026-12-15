package server

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/idempotency"
)

// idempotencyTable is where the keys were kept before they had files of their own.
const idempotencyTable = "api_idempotency"

// openIdempotency opens the remembered Idempotency-Keys, beside the sessions. Those an earlier version kept in the
// database are taken over once, so a request sent again across the update still gets its first answer.
func (d *Daemon) openIdempotency() error {
	l, err := idempotency.Open(filepath.Join(d.cfg.Sessions.Root, "idempotency"), idempotency.Options{
		Keep: v1IdemTTL, Stale: v1IdemStale, Rotate: time.Hour, Sync: d.cfg.Sessions.Fsync,
	})
	if err != nil {
		return err
	}
	d.idempotency = l
	if d.gdb == nil || !d.gdb.Migrator().HasTable(idempotencyTable) {
		return nil
	}
	var rows []struct {
		Scope, Key, RequestHash string
		Status                  int
		Body                    []byte
		CreatedAt               time.Time
	}
	if err := d.gdb.Table(idempotencyTable).Where("created_at >= ?", time.Now().Add(-v1IdemTTL)).Find(&rows).Error; err != nil {
		return fmt.Errorf("idempotency: read the former table: %w", err)
	}
	for _, r := range rows {
		if err := l.Import(r.Scope, r.Key, r.RequestHash, r.CreatedAt, idempotency.Answer{Status: r.Status, Body: r.Body}); err != nil {
			return err
		}
	}
	return d.gdb.Migrator().DropTable(idempotencyTable)
}
