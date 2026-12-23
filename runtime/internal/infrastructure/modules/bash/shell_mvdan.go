package bash

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

func envToSlice(env expand.Environ) []string {
	var out []string
	env.Each(func(name string, vr expand.Variable) bool {
		if vr.IsSet() {
			out = append(out, name+"="+vr.String())
		}
		return true
	})
	return out
}

func runMvdanSh(ctx context.Context, command, dir string, env []string, maxOut int, input string, timeout time.Duration) cmdResult {
	return runMvdanShWithSpill(ctx, command, dir, env, maxOut, input, timeout, nil)
}

func runMvdanShWithSpill(ctx context.Context, command, dir string, env []string, maxOut int, input string, timeout time.Duration, spill *spillover) cmdResult {
	cctx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var stdin io.Reader
	if input != "" {
		stdin = strings.NewReader(input)
	} else if r := tool.StdinPipeFromContext(ctx); r != nil {
		stdin = r
	}

	stdout := newBoundedBufWithSpill(maxOut, spill, "stdout")
	stderr := newBoundedBufWithSpill(maxOut, spill, "stderr")
	var outW io.Writer = stdout
	var errW io.Writer = stderr
	if sink := tool.LiveSinkFromContext(ctx); sink != nil {
		outW = io.MultiWriter(stdout, sink)
		errW = io.MultiWriter(stderr, sink)
	}

	f, parseErr := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if parseErr != nil {
		return cmdResult{
			Stdout:   "",
			Stderr:   fmt.Sprintf("shell parse error: %v", parseErr),
			ExitCode: 2,
			Cwd:      dir,
		}
	}

	runner, err := interp.New(
		interp.Dir(dir),
		interp.StdIO(stdin, outW, errW),
		interp.Env(expand.ListEnviron(env...)),
		interp.ExecHandlers(func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
			return func(ctx context.Context, args []string) error {
				path, lookErr := exec.LookPath(args[0])
				if lookErr != nil {
					return next(ctx, args)
				}
				hc := interp.HandlerCtx(ctx)
				cmd := exec.CommandContext(ctx, path, args[1:]...)
				cmd.Dir = hc.Dir
				cmd.Env = envToSlice(hc.Env)
				cmd.Stdin = hc.Stdin
				cmd.Stdout = hc.Stdout
				cmd.Stderr = hc.Stderr
				setSysProc(cmd)
				cmd.Cancel = func() error {
					if cmd.Process != nil {
						killProcessTree(cmd.Process.Pid)
					}
					return nil
				}
				cmd.WaitDelay = 3 * time.Second
				if err := cmd.Run(); err != nil {
					var exitErr *exec.ExitError
					if errors.As(err, &exitErr) {
						code := exitErr.ExitCode()
						if code < 0 || code > 255 {
							code = 130
						}
						return interp.NewExitStatus(uint8(code))
					}
					return err
				}
				return nil
			}
		}),
		interp.OpenHandler(func(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
			if path == "/dev/null" || strings.EqualFold(path, "nul") {
				return mvdanDevNull{}, nil
			}
			return os.OpenFile(path, flag, perm)
		}),
	)
	if err != nil {
		return cmdResult{
			Stdout:   "",
			Stderr:   fmt.Sprintf("shell init error: %v", err),
			ExitCode: 2,
			Cwd:      dir,
		}
	}

	runErr := runner.Run(cctx, f)

	res := cmdResult{
		Stdout: trimTrailing(stdout.String()),
		Stderr: trimTrailing(stderr.String()),
		Cwd:    dir,
	}

	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		res.Cancelled = true
		res.ExitCode = 130
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		res.TimedOut = true
		res.ExitCode = 124
	case runErr != nil:
		if status, ok := interp.IsExitStatus(runErr); ok {
			res.ExitCode = int(status)
		} else {
			if res.Stderr == "" {
				res.Stderr = runErr.Error()
			}
			res.ExitCode = 1
		}
	}
	return res
}

type mvdanDevNull struct{}

func (mvdanDevNull) Read(_ []byte) (int, error)  { return 0, io.EOF }
func (mvdanDevNull) Write(p []byte) (int, error) { return len(p), nil }
func (mvdanDevNull) Close() error                { return nil }
