package server

import (
	"context"
	"runtime/debug"
	"time"

	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/filesystem"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const (
	quietBeforeRelease = 15 * time.Second
	bootSettleRelease  = 5 * time.Second
)

func releaseWhenQuiet(ctx context.Context, every time.Duration, activity func() uint64, release func()) {
	t := time.NewTicker(every)
	defer t.Stop()
	seen, released := activity(), activity()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := activity()
			if now == seen && now != released {
				release()
				released = now
			}
			seen = now
		}
	}
}

func (d *Daemon) noteMemoryActivity() {
	if d != nil {
		d.memActivity.Add(1)
	}
}

func (d *Daemon) memoryActivityCount() uint64 {
	var total uint64
	if d.sessionRunner != nil {
		total += d.sessionRunner.turnsEnded.Load()
	}
	if d.sessionStore != nil {
		total += d.sessionStore.Stats().StatesEvicted
	}
	total += d.memActivity.Load()
	return total
}

func releaseIdleDaemonMemory() {
	filesystem.PurgeIdleCaches()
	debug.FreeOSMemory()
}

func (d *Daemon) startMemoryRelease(ctx context.Context) {
	safego.Go("server.releaseBootMemory", func() {
		select {
		case <-time.After(bootSettleRelease):
			releaseIdleDaemonMemory()
		case <-ctx.Done():
		}
	})
	safego.Go("server.releaseWhenQuiet", func() {
		releaseWhenQuiet(ctx, quietBeforeRelease, d.memoryActivityCount, releaseIdleDaemonMemory)
	})
}
