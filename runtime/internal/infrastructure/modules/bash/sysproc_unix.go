//go:build !windows

package bash

import (
	"os/exec"
	"syscall"

	"github.com/tidert/tidert/runtime/internal/application/bgtask"
	"github.com/tidert/tidert/runtime/internal/platform/procattr"
)

var (
	errSignalINT  = bgtask.ErrSignalINT
	errSignalTERM = bgtask.ErrSignalTERM
)

const (
	syscallSIGINT  = syscall.SIGINT
	syscallSIGTERM = syscall.SIGTERM
)

func setSysProc(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	procattr.DieWithParent(c)
}

func killProcessTree(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func signalProcessTree(pid int, sig syscall.Signal) {
	_ = syscall.Kill(-pid, sig)
	_ = syscall.Kill(pid, sig)
}
