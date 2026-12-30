//go:build !windows

package fsutil

import (
	"os"
	"syscall"
)

var errLocked = syscall.EWOULDBLOCK

func tryLock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
