package sessionstore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func journalBus(t *testing.T, root string) (*Bus, func()) {
	t.Helper()
	paths := NewPaths(root)
	fl, err := NewDiskFlusher(DiskFlusherConfig{Paths: paths, NumShards: 1, QueueCapPerShard: 64, BatchMax: 8, FlushInterval: time.Millisecond, FDCachePerShard: 4, PerSidQuotaPct: 80, Fsync: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := fl.Start(); err != nil {
		t.Fatal(err)
	}
	bus, err := NewBus(BusConfig{Paths: paths, Flusher: fl, EvictionInterval: time.Hour, StateIdleEvictAfter: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return bus, func() { _ = bus.Stop(context.Background()); _ = fl.Stop(context.Background()) }
}

func contents(t *testing.T, bus *Bus, sid string) string {
	t.Helper()
	st, err := bus.State(sid)
	if err != nil {
		t.Fatalf("the conversation does not load: %v", err)
	}
	st.RLock()
	defer st.RUnlock()
	var out []string
	for _, m := range st.Messages {
		out = append(out, m.Content)
	}
	return strings.Join(out, ",")
}

// A kill or a full disk can cut a write in the middle of a line. The line was never confirmed; what came before and
// what comes after must be intact.
func TestJournal_ACutWriteLosesNothingElse(t *testing.T) {
	const sid = "s1"
	ctx := context.Background()
	for name, cut := range map[string]func([]byte) []byte{
		"in the middle of a line": func(line []byte) []byte { return line[:len(line)/2] },
		"after one byte":          func(line []byte) []byte { return line[:1] },
		"before the line feed":    func(line []byte) []byte { return line[:len(line)-1] },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			bus, stop := journalBus(t, root)
			for _, c := range []string{"one", "two", "cut"} {
				if _, err := bus.AppendDurable(ctx, msgEvent(sid, c)); err != nil {
					t.Fatal(err)
				}
			}
			stop()
			path := NewPaths(root).EventsFile(sid)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.SplitAfter(string(raw), "\n")
			kept := strings.Join(lines[:2], "") + string(cut([]byte(lines[2])))
			if err := os.WriteFile(path, []byte(kept), 0o644); err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(NewPaths(root).MetaFile(sid))

			bus, stop = journalBus(t, root)
			if _, err := bus.AppendDurable(ctx, msgEvent(sid, "after")); err != nil {
				t.Fatal(err)
			}
			if got := contents(t, bus, sid); !strings.HasPrefix(got, "one,two") || !strings.HasSuffix(got, ",after") {
				t.Errorf("in memory: %s", got)
			}
			stop()

			bus, stop = journalBus(t, root)
			defer stop()
			if got := contents(t, bus, sid); !strings.HasPrefix(got, "one,two") || !strings.HasSuffix(got, ",after") {
				t.Errorf("read back: %s", got)
			}
		})
	}
}

// Servers that ran before cut writes were mended have journals where a confirmed line follows a cut one on the same line.
func TestJournal_AConfirmedLineGluedToACutOneIsRead(t *testing.T) {
	const sid = "s1"
	root := t.TempDir()
	bus, stop := journalBus(t, root)
	for _, c := range []string{"one", "cut", "glued", "last"} {
		if _, err := bus.AppendDurable(context.Background(), msgEvent(sid, c)); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	path := NewPaths(root).EventsFile(sid)
	raw, _ := os.ReadFile(path)
	l := strings.SplitAfter(string(raw), "\n")
	if err := os.WriteFile(path, []byte(l[0]+l[1][:len(l[1])/2]+l[2]+l[3]), 0o644); err != nil {
		t.Fatal(err)
	}
	bus, stop = journalBus(t, root)
	defer stop()
	if got := contents(t, bus, sid); got != "one,glued,last" {
		t.Fatalf("got %s, want every confirmed line", got)
	}
}

// One damaged line must not cost the whole conversation, and the damage is kept aside.
func TestJournal_ADamagedLineCostsOnlyItself(t *testing.T) {
	const sid = "s1"
	root := t.TempDir()
	bus, stop := journalBus(t, root)
	for _, c := range []string{"one", "two", "three"} {
		if _, err := bus.AppendDurable(context.Background(), msgEvent(sid, c)); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	path := NewPaths(root).EventsFile(sid)
	raw, _ := os.ReadFile(path)
	l := strings.SplitAfter(string(raw), "\n")
	if err := os.WriteFile(path, []byte(l[0]+"\x00\x00garbage\n"+l[2]), 0o644); err != nil {
		t.Fatal(err)
	}
	bus, stop = journalBus(t, root)
	defer stop()
	if _, err := bus.AppendDurable(context.Background(), msgEvent(sid, "four")); err != nil {
		t.Fatal(err)
	}
	if got := contents(t, bus, sid); got != "one,three,four" {
		t.Fatalf("got %s", got)
	}
	if kept, err := os.ReadFile(NewPaths(root).QuarantineFile(sid)); err != nil || !strings.Contains(string(kept), "garbage") {
		t.Fatalf("the damaged line is kept aside in %s: %q %v", filepath.Base(NewPaths(root).QuarantineFile(sid)), kept, err)
	}
}
