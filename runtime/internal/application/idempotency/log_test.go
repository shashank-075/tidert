package idempotency

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct{ ns atomic.Int64 }

func (c *clock) now() time.Time          { return time.Unix(0, c.ns.Load()) }
func (c *clock) advance(d time.Duration) { c.ns.Add(int64(d)) }

func openAt(t *testing.T, dir string, c *clock) *Log {
	t.Helper()
	c.advance(time.Millisecond)
	l, err := Open(dir, Options{Keep: 24 * time.Hour, Stale: 10 * time.Minute, Rotate: time.Hour, Sync: true, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func newClock() *clock {
	c := &clock{}
	c.ns.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	return c
}

func begin(t *testing.T, l *Log, scope, key, hash string, want State) Answer {
	t.Helper()
	got, a, err := l.Begin(scope, key, hash)
	if err != nil || got != want {
		t.Fatalf("Begin(%s, %s, %s) = %v, %v; want %v", scope, key, hash, got, err, want)
	}
	return a
}

func TestLog_AnswersSurviveAProcessKilledWithoutClosing(t *testing.T) {
	dir, c := t.TempDir(), newClock()
	l := openAt(t, dir, c)
	begin(t, l, "a", "done", "h", Started)
	if err := l.Finish("a", "done", Answer{201, []byte(`{"id":1}`)}); err != nil {
		t.Fatal(err)
	}
	begin(t, l, "a", "cut", "h", Started)
	begin(t, l, "a", "refused", "h", Started)
	if err := l.Release("a", "refused"); err != nil {
		t.Fatal(err)
	}
	names, _ := filepath.Glob(filepath.Join(dir, "*"+fileExt))
	f, _ := os.OpenFile(names[len(names)-1], os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"k":"a\nhalf","h":"h`)
	_ = f.Close()

	l = openAt(t, dir, c)
	if a := begin(t, l, "a", "done", "h", Replay); a.Status != 201 || string(a.Body) != `{"id":1}` {
		t.Fatalf("the first answer: %d %s", a.Status, a.Body)
	}
	begin(t, l, "a", "done", "other", Reused)
	begin(t, l, "b", "done", "h", Started)
	begin(t, l, "a", "cut", "h", Running)
	begin(t, l, "a", "refused", "h", Started)
	begin(t, l, "a", "half", "h", Started)
	c.advance(10 * time.Minute)
	begin(t, l, "a", "cut", "h", Started)
}

func TestLog_ForgetsAfterKeepAndRemovesItsFiles(t *testing.T) {
	dir, c := t.TempDir(), newClock()
	l := openAt(t, dir, c)
	for h := range 60 {
		k := fmt.Sprint("k", h)
		begin(t, l, "a", k, "h", Started)
		if err := l.Finish("a", k, Answer{Status: 200}); err != nil {
			t.Fatal(err)
		}
		c.advance(time.Hour)
	}
	begin(t, l, "a", "k59", "h", Replay)
	begin(t, l, "a", "k0", "h", Started)
	names, _ := filepath.Glob(filepath.Join(dir, "*"+fileExt))
	if len(names) > 26 || len(l.index) > 26 {
		t.Fatalf("a day is kept: %d files, %d keys", len(names), len(l.index))
	}
}

func TestLog_OnlyOneOfManyConcurrentRequestsStarts(t *testing.T) {
	l := openAt(t, t.TempDir(), newClock())
	var started atomic.Int32
	var wg sync.WaitGroup
	for i := range 400 {
		wg.Go(func() {
			key := fmt.Sprint("k", i%20)
			st, _, err := l.Begin("a", key, "h")
			if err != nil {
				t.Error(err)
			}
			if st == Started {
				started.Add(1)
				if err := l.Finish("a", key, Answer{Status: 200, Body: []byte(key)}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if started.Load() != 20 {
		t.Fatalf("20 keys, %d requests ran", started.Load())
	}
	for i := range 20 {
		key := fmt.Sprint("k", i)
		if a := begin(t, l, "a", key, "h", Replay); string(a.Body) != key {
			t.Fatalf("%s got %s", key, a.Body)
		}
	}
}
