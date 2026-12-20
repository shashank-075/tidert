package memwatch

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWatcher_DumpsAboveThresholdThenOnlyOnGrowth(t *testing.T) {
	dir := t.TempDir()
	heap := uint64(100 << 20)
	w := &watcher{cfg: Config{ThresholdMB: 200, Dir: dir, Read: func() uint64 { return heap }}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	now := time.Now()
	if w.check(now) {
		t.Fatal("below the threshold nothing is written")
	}
	heap = 250 << 20
	if !w.check(now) {
		t.Fatal("above the threshold a profile is written")
	}
	entries, _ := os.ReadDir(dir)
	var heapFile, gorFile bool
	for _, e := range entries {
		heapFile = heapFile || strings.HasPrefix(e.Name(), "heap-")
		gorFile = gorFile || strings.HasPrefix(e.Name(), "goroutines-")
	}
	if !heapFile || !gorFile {
		t.Fatalf("heap and goroutine files expected, got %v", entries)
	}
	heap = 300 << 20
	if w.check(now.Add(2 * time.Minute)) {
		t.Fatal("a small growth does not dump again")
	}
	heap = 400 << 20
	if w.check(now.Add(30 * time.Second)) {
		t.Fatal("never twice within a minute")
	}
	if !w.check(now.Add(2 * time.Minute)) {
		t.Fatal("half again above the last dump writes a new profile")
	}
}

func TestPprof_OnlyOnLoopback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := servePprof(ctx, "0.0.0.0:0", log); err == nil {
		t.Fatal("a public address is refused")
	}
	if loopback("10.0.0.1:6060") || !loopback("127.0.0.1:6060") || !loopback("localhost:6060") || !loopback("[::1]:6060") {
		t.Fatal("loopback detection")
	}
	if err := servePprof(ctx, "127.0.0.1:0", log); err != nil {
		t.Fatalf("loopback pprof starts: %v", err)
	}
}

func TestFromEnv_DefaultsTheDumpDirUnderData(t *testing.T) {
	t.Setenv(envThreshold, "3000")
	t.Setenv(envDir, "")
	t.Setenv(envPprofAddr, "127.0.0.1:6060")
	c := FromEnv("/data")
	if c.ThresholdMB != 3000 || c.Dir != filepath.Join("/data", "diag") || c.PprofAddr != "127.0.0.1:6060" {
		t.Fatalf("config from env: %+v", c)
	}
	_ = http.StatusOK
}

func TestTuneTargets_OnlyTunesSingleUserLocalProfile(t *testing.T) {
	if lim, gc := TuneTargets(16<<30, false); lim != 0 || gc != 0 {
		t.Fatalf("server or self-hosted profile must not auto-tune GC: got limit=%d gc=%d", lim, gc)
	}
	if lim, gc := TuneTargets(4<<30, true); lim != 192<<20 || gc != 70 {
		t.Fatalf("4 GiB local targets = (%d, %d), want (192 MiB, 70)", lim, gc)
	}
	if lim, gc := TuneTargets(8<<30, true); lim != 288<<20 || gc != 80 {
		t.Fatalf("8 GiB local targets = (%d, %d), want (288 MiB, 80)", lim, gc)
	}
	if lim, gc := TuneTargets(16<<30, true); lim != 448<<20 || gc != 85 {
		t.Fatalf("16 GiB local targets = (%d, %d), want (448 MiB, 85)", lim, gc)
	}
}
