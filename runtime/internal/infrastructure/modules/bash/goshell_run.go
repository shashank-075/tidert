package bash

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/bash/goshell"
)

func runGoShell(ctx context.Context, command, dir string, env []string, maxOut int, input string, timeout time.Duration) cmdResult {
	return runGoShellWithSpill(ctx, command, dir, env, maxOut, input, timeout, nil)
}

func runGoShellWithSpill(ctx context.Context, command, dir string, env []string, maxOut int, input string, timeout time.Duration, spill *spillover) cmdResult {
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

	code, err := goshell.Run(cctx, command, dir, env, stdin, outW, errW)

	res := cmdResult{
		Stdout:   trimTrailing(stdout.String()),
		Stderr:   trimTrailing(stderr.String()),
		ExitCode: code,
		Cwd:      dir,
	}
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		res.Cancelled = true
		res.ExitCode = 130
	case errors.Is(cctx.Err(), context.DeadlineExceeded):
		res.TimedOut = true
		res.ExitCode = 124
	case err != nil:
		if res.Stderr == "" {
			res.Stderr = err.Error()
		}
		if res.ExitCode == 0 {
			res.ExitCode = 2
		}
	}
	return res
}
