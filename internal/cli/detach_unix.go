//go:build !windows

package cli

import (
	"os/exec"
	"syscall"
)

// detach gives the daemon its own session, so closing the terminal or pressing
// Ctrl-C there does not stop it.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
