package bash

import (
	"context"
	"io"
	"regexp"
	"strings"
	"syscall"
	"time"

	gopty "github.com/aymanbagabas/go-pty"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

var ansiEscape = regexp.MustCompile(
	`\x1b(\[[0-9;]*[mGKHFABCDJSTPl h]|` +
		`\][^\x07\x1b]*(?:\x07|\x1b\\)|` +
		`[()][AB012]|` +
		`[=>78MNOPcH]|` +
		`\[[0-9;]*[a-zA-Z])`)

func stripANSI(s string) string {
	return ansiEscape.ReplaceAllString(s, "")
}

func runWithPTY(ctx context.Context, kind, shellPath, command, dir string, env []string, maxOut int, timeout time.Duration, promptWait time.Duration, j *jail) cmdResult {
	return runWithPTYWithSpill(ctx, kind, shellPath, command, dir, env, maxOut, "", timeout, promptWait, j, nil)
}

func runWithPTYWithSpill(ctx context.Context, kind, shellPath, command, dir string, env []string, maxOut int, input string, timeout time.Duration, promptWait time.Duration, j *jail, spill *spillover) cmdResult {
	var cctx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		cctx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		cctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	pt, err := gopty.New()
	if err != nil {
		res, _ := runDetachedWithSpill(ctx, kind, shellPath, command, dir, env, maxOut, input, timeout, promptWait, j, spill)
		if res.Stderr != "" {
			res.Stderr = "[pty unavailable, ran without tty] " + res.Stderr
		} else {
			res.Stdout = "[pty unavailable, ran without tty] " + res.Stdout
		}
		return res
	}
	defer pt.Close()

	_ = pt.Resize(220, 50)

	var cmd *gopty.Cmd
	switch kind {
	case "powershell", "pwsh":
		bin, argv := j.command(shellPath, []string{"-NonInteractive", "-Command", command}, env)
		cmd = pt.CommandContext(cctx, bin, argv...)
	default:
		bin, argv := j.command(shellPath, []string{"-c", command}, env)
		cmd = pt.CommandContext(cctx, bin, argv...)
	}
	cmd.Dir = dir
	cmd.Env = env
	cg, cgErr := j.limits()
	if cgErr != nil {
		return cmdResult{Stderr: cgErr.Error(), ExitCode: -1, Cwd: dir}
	}
	defer cg.Close()
	if cg != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
		cg.AttachAttr(cmd.SysProcAttr)
	}

	if err := cmd.Start(); err != nil {
		res, _ := runDetachedWithSpill(ctx, kind, shellPath, command, dir, env, maxOut, input, timeout, promptWait, j, spill)
		return res
	}

	stdinPipe := tool.StdinPipeFromContext(ctx)
	if input != "" {
		go func() {
			defer safego.Recover("bash.runWithPTY.input")
			_, _ = io.WriteString(pt, input)
		}()
	} else if stdinPipe != nil {
		go func() {
			defer safego.Recover("bash.runWithPTY.stdinPipe")
			b := make([]byte, 4096)
			for {
				n, rerr := stdinPipe.Read(b)
				if n > 0 {
					if _, werr := pt.Write(b[:n]); werr != nil {
						break
					}
				}
				if rerr != nil {
					break
				}
			}
		}()
		go func() {
			defer safego.Recover("bash.runWithPTY.stdinClose")
			<-cctx.Done()
			if rc, ok := stdinPipe.(io.Closer); ok {
				_ = rc.Close()
			}
		}()
	}

	liveSink := tool.LiveSinkFromContext(ctx)
	buf := newBoundedBufWithSpill(maxOut, spill, "pty")
	drainDone := make(chan struct{})
	go func() {
		defer safego.Recover("bash.runWithPTY")
		defer close(drainDone)
		b := make([]byte, 4096)
		for {
			n, rerr := pt.Read(b)
			if n > 0 {
				chunk := b[:n]
				_, _ = buf.Write(chunk)
				if liveSink != nil {
					clean := strings.ReplaceAll(stripANSI(string(chunk)), "\r\n", "\n")
					_, _ = io.WriteString(liveSink, clean)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	waitCh := make(chan error, 1)
	go func() {
		defer safego.Recover("bash.runWithPTY")
		waitCh <- cmd.Wait()
	}()

	killChild := func(cause error) {
		if cmd.Process == nil {
			return
		}
		switch cause {
		case errSignalINT:
			signalProcessTree(cmd.Process.Pid, syscallSIGINT)
		case errSignalTERM:
			signalProcessTree(cmd.Process.Pid, syscallSIGTERM)
		default:
			killProcessTree(cmd.Process.Pid)
		}
	}

	waitBounded := func() {
		select {
		case <-waitCh:
		case <-time.After(3 * time.Second):
			if cmd.Process != nil {
				killProcessTree(cmd.Process.Pid)
			}
			select {
			case <-waitCh:
			case <-time.After(500 * time.Millisecond):
			}
		}
	}

	promptCh := make(chan struct{}, 1)
	watchDone := make(chan struct{})
	if input == "" && stdinPipe == nil && promptWait > 0 {
		go func() {
			defer safego.Recover("bash.runWithPTY")
			t := time.NewTicker(500 * time.Millisecond)
			defer t.Stop()
			lastBytes := 0
			lastGrowth := time.Now()
			for {
				select {
				case <-watchDone:
					return
				case <-t.C:
					curBytes := buf.TotalBytes()
					if curBytes != lastBytes {
						lastBytes = curBytes
						lastGrowth = time.Now()
					}
					idle := time.Since(lastGrowth)
					tail := stripANSI(buf.TailString())
					blockingPrompt := curBytes > 0 && looksLikePrompt(tail) && idle >= promptGraceWindow
					totalSilence := curBytes == 0 && idle >= promptWait
					if blockingPrompt || totalSilence {
						select {
						case promptCh <- struct{}{}:
						default:
						}
						return
					}
				}
			}
		}()
	}

	var exitCode int
	var timedOut, cancelled, waitingForInput bool

	select {
	case waitErr := <-waitCh:
		close(watchDone)
		if waitErr != nil {
			if ps := cmd.ProcessState; ps != nil {
				exitCode = ps.ExitCode()
				if exitCode < 0 {
					exitCode = 1
				}
			} else {
				exitCode = 1
			}
		}
		select {
		case <-drainDone:
		case <-time.After(300 * time.Millisecond):
		}

	case <-promptCh:
		close(watchDone)
		waitingForInput = true
		killChild(nil)
		cancel()
		pt.Close()
		waitBounded()
		if exitCode == 0 {
			exitCode = 130
		}

	case <-cctx.Done():
		close(watchDone)
		cause := context.Cause(ctx)
		if ctx.Err() != nil {
			cancelled = true
			killChild(cause)
			if cause == errSignalTERM {
				exitCode = 143
			} else {
				exitCode = 130
			}
		} else {
			timedOut = true
			killChild(nil)
			exitCode = 124
		}
		pt.Close()
		waitBounded()
	}

	raw := buf.String()
	out := stripANSI(raw)
	out = strings.ReplaceAll(out, "\r\n", "\n")
	out = strings.ReplaceAll(out, "\r", "\n")

	return cmdResult{
		Stdout:          trimTrailing(out),
		Stderr:          strings.TrimPrefix(oomNote(cg), "\n"),
		ExitCode:        exitCode,
		Cwd:             dir,
		TimedOut:        timedOut,
		Cancelled:       cancelled,
		WaitingForInput: waitingForInput,
	}
}
