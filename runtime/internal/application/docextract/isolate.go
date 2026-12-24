package docextract

import (
	"bytes"
	"context"
	"github.com/tidert/tidert/runtime/internal/platform/procattr"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"io"
	"os"
	"os/exec"
	"runtime/metrics"
	"time"
)

const (
	childEnv     = "TIDE_DOCEXTRACT_CHILD"
	childKindEnv = "TIDE_DOCEXTRACT_KIND"
)

var (
	isolateTimeout        = 30 * time.Second
	childHeapLimit uint64 = 1 << 30
	maxInputBytes  int64  = 64 << 20
	maxOutputBytes        = 16 << 20
	childPoll             = 20 * time.Millisecond
)

func init() {
	if os.Getenv(childEnv) != "1" {
		return
	}
	os.Exit(runChild(os.Stdin, os.Stdout))
}

func runChild(in io.Reader, out io.Writer) int {
	safego.Go("docextract.guardHeap", func() { guardHeap(childHeapLimit, childPoll) })
	data, err := io.ReadAll(io.LimitReader(in, maxInputBytes))
	if err != nil {
		return 2
	}
	text := extractInProcess(os.Getenv(childKindEnv), data)
	if len(text) > maxOutputBytes {
		text = text[:maxOutputBytes]
	}
	if _, err := io.WriteString(out, text); err != nil {
		return 2
	}
	return 0
}

func guardHeap(limit uint64, every time.Duration) {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	for {
		metrics.Read(s)
		if s[0].Value.Kind() == metrics.KindUint64 && s[0].Value.Uint64() > limit {
			os.Exit(3)
		}
		time.Sleep(every)
	}
}

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func extractIsolated(k string, data []byte) string {
	if int64(len(data)) > maxInputBytes {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), isolateTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe)
	cmd.Env = append(os.Environ(), childEnv+"=1", childKindEnv+"="+k)
	cmd.Stdin = bytes.NewReader(data)
	out := &cappedBuffer{max: maxOutputBytes}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	procattr.DieWithParent(cmd)
	if err := cmd.Run(); err != nil {
		return ""
	}
	return out.buf.String()
}
