package integration_test

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm/logger"

	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/db"
)

type sqlRecorder struct {
	logger.Interface
	mu  sync.Mutex
	on  bool
	sql []string
	// writes: every write, background ones included, while watching: what may
	// have emptied a cache when a measure fails.
	watching bool
	writes   []string
}

func (r *sqlRecorder) watchWrites(on bool) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.writes
	r.watching, r.writes = on, nil
	return out
}

func (r *sqlRecorder) LogMode(logger.LogLevel) logger.Interface { return r }

func (r *sqlRecorder) Trace(ctx context.Context, _ time.Time, statement func() (string, int64), _ error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.watching {
		if sql, _ := statement(); !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(sql)), "SELECT") {
			r.writes = append(r.writes, sql)
		}
	}
	if !r.on || db.IsBackground(ctx) {
		return
	}
	if sql, _ := statement(); strings.TrimSpace(sql) != "" {
		r.sql = append(r.sql, sql+"  <- "+sqlOrigin())
	}
}

func sqlOrigin() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	first, root := "", ""
	for {
		f, more := frames.Next()
		if (strings.Contains(f.Function, "tide/runtime/internal/") || strings.Contains(f.Function, "tide/harness/internal/")) && !strings.Contains(f.Function, "persistence/db") && !strings.Contains(f.Function, "hot_path_sql_test") && !strings.Contains(f.Function, "internal/tasks.") && !strings.Contains(f.Function, "internal/platform/safego") {
			name := f.Function[strings.LastIndex(f.Function, "/")+1:]
			if first == "" {
				first = name
			}
			root = name
		}
		if !more {
			break
		}
	}
	if first == root {
		return first
	}
	return first + " (from " + root + ")"
}

func (r *sqlRecorder) record(on bool) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sql
	r.on, r.sql = on, nil
	return out
}

const hotPathApp = `schema_version: 1
app: { app_id: hot-path, name: Hot path, version: "0.1.0", description: "One agent.", author: "test" }
runtime: { mode: conversation }
agents:
  - id: main
    role: worker
    brain: { provider: openai, backend: openai_compat, model: gpt-4.1, config: { api_key: k, base_url: "%s/v1" } }
    system_prompt: "You are a helpful assistant."
`
