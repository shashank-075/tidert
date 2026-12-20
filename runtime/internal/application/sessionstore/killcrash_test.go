//go:build linux

package sessionstore

import (
	"bufio"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const crashChildEnv = "TIDE_SESSIONSTORE_CRASH_CHILD"

// crashChild runs in the child process: it appends durable events to a few
// sessions for ever and prints each one the store confirms.
func crashChild(root string, round int) {
	paths := NewPaths(root)
	flusher, err := NewDiskFlusher(DiskFlusherConfig{
		Paths: paths, NumShards: 4, QueueCapPerShard: 4096, BatchMax: 256,
		FlushInterval: 2 * time.Millisecond, FDCachePerShard: 16, PerSidQuotaPct: 80, Fsync: true,
	})
	if err != nil {
		panic(err)
	}
	if err := flusher.Start(); err != nil {
		panic(err)
	}
	bus, err := NewBus(BusConfig{Paths: paths, Flusher: flusher, EvictionInterval: time.Hour, StateIdleEvictAfter: time.Hour})
	if err != nil {
		panic(err)
	}
	if err := bus.Start(context.Background()); err != nil {
		panic(err)
	}
	out := bufio.NewWriter(os.Stdout)
	for i := 0; ; i++ {
		sid := fmt.Sprintf("s-%d", (i+round)%5)
		if i%7 == 0 {
			sid = fmt.Sprintf("s-round-%d", round)
		}
		content := fmt.Sprintf("r%d-i%d", round, i)
		seq, err := bus.AppendDurable(context.Background(), msgEvent(sid, content))
		if err != nil {
			panic(err)
		}
		fmt.Fprintf(out, "ACK %s %d %s\n", sid, seq, content)
		out.Flush()
		if i%5 == 0 {
			_ = bus.SyncMetaToDisk(sid)
		}
	}
}

func TestMain(m *testing.M) {
	if root := os.Getenv(crashChildEnv); root != "" {
		round, _ := strconv.Atoi(os.Getenv(crashChildEnv + "_ROUND"))
		crashChild(root, round)
		return
	}
	os.Exit(m.Run())
}

// The process is killed (SIGKILL) at random moments, again and again on the
// same directory: every event the store confirmed before a kill is there, and
// every session still loads, as the daemon loads it.
func TestKill_EveryConfirmedEventSurvivesRepeatedKills(t *testing.T) {
	if testing.Short() {
		t.Skip("starts and kills a child process many times")
	}
	root := t.TempDir()
	confirmedBy := map[string]map[uint64]string{}
	rounds := 25
	for round := range rounds {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), crashChildEnv+"="+root, crashChildEnv+"_ROUND="+strconv.Itoa(round))
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := make(chan string, 1024)
		go func() {
			sc := bufio.NewScanner(stdout)
			for sc.Scan() {
				lines <- sc.Text()
			}
			close(lines)
		}()
		time.Sleep(time.Duration(30+rand.IntN(120)) * time.Millisecond)
		_ = cmd.Process.Signal(syscall.SIGKILL)
		for line := range lines {
			f := strings.Fields(line)
			if len(f) != 4 || f[0] != "ACK" {
				continue
			}
			seq, _ := strconv.ParseUint(f[2], 10, 64)
			if confirmedBy[f[1]] == nil {
				confirmedBy[f[1]] = map[uint64]string{}
			}
			confirmedBy[f[1]][seq] = f[3]
		}
		_ = cmd.Wait()
	}
	total := 0
	bus, stop := journalBus(t, root)
	defer stop()
	for sid, want := range confirmedBy {
		res, err := bus.load(sid)
		if err != nil {
			t.Fatalf("%s does not load after %d kills: %v", sid, rounds, err)
		}
		got := map[uint64]string{}
		if res.BadEventLines > 1 {
			t.Fatalf("%s has %d damaged lines: only its last one can be cut", sid, res.BadEventLines)
		}
		for _, msg := range res.State.Messages {
			got[msg.Seq] = msg.Content
		}
		for seq, content := range want {
			if got[seq] != content {
				t.Fatalf("%s seq %d (%s) was confirmed, then lost by a kill (have %q)", sid, seq, content, got[seq])
			}
			total++
		}
	}
	if total == 0 {
		t.Fatal("no event was confirmed: the child did not run")
	}
	t.Logf("%d confirmed events in %d sessions survived %d kills", total, len(confirmedBy), rounds)
}
