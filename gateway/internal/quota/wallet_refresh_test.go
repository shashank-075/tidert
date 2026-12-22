package quota

import (
	"context"
	"sync"
	"testing"

	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

// A top-up, or the periodic reload, reads the balance from the database while requests are still being debited
// there. What they spent must stay spent.
func TestAReloadNeverGivesBackWhatWasSpent(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	if _, err := pool.Exec(ctx, `INSERT INTO gateway_plans (id, name, is_default) VALUES ('free','Free',true)`); err != nil {
		t.Fatal(err)
	}
	for name, reload := range map[string]func(*Engine){
		"one user":   func(e *Engine) { e.RefreshUserOverage(ctx, "one user") },
		"every user": func(e *Engine) { e.RefreshOverage(ctx) },
	} {
		if _, err := pool.CreditOverage(ctx, name, 1000); err != nil {
			t.Fatal(err)
		}
		e := NewEngine(pool, nil)
		e.RefreshOverage(ctx)
		var wg sync.WaitGroup
		stop, cancel := context.WithCancel(ctx)
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for stop.Err() == nil {
					reload(e)
				}
			}()
		}
		for spent := 1.0; spent <= 300; spent++ {
			e.ChargeOverage(name, 1)
			if left := e.OverageBalance(name); left > 1000-spent {
				t.Errorf("%s: $%v spent of $1000, and the balance reads $%v", name, spent, left)
				break
			}
		}
		cancel()
		wg.Wait()
	}
}
