package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const lockTimeout = time.Minute

// Lock takes an exclusive lock on the file at path, creating it if needed, and
// waits its turn if another process holds it. The lock ends when the returned
// function is called or the process exits.
func Lock(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(lockTimeout); ; time.Sleep(20 * time.Millisecond) {
		err := tryLock(f)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, errLocked) || time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("locking %s: %w", path, err)
		}
	}
}
