//go:build unix

package platform

import (
	"fmt"
	"os"
	"syscall"
)

// FileLock prevents two gateway instances from fighting over the same ports
// and configuration files.
type FileLock struct {
	file *os.File
}

// AcquireLock takes an exclusive, non-blocking lock on path.
func AcquireLock(path string) (*FileLock, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("another instance is already running (%s): %w", path, err)
	}
	_ = file.Truncate(0)
	_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
	_ = file.Sync()
	return &FileLock{file: file}, nil
}

// Release drops the lock.
func (l *FileLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}
