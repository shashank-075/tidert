//go:build !linux

package procattr

import "os/exec"

func DieWithParent(cmd *exec.Cmd) {}
