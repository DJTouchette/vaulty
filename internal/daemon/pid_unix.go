//go:build !windows

package daemon

import (
	"os"
	"syscall"
)

// IsProcessAlive checks whether the process with the given PID is still running.
// On Unix, sending signal 0 checks for existence without affecting the process.
func IsProcessAlive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	return err == nil || err == syscall.EPERM
}
