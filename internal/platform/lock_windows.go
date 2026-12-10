//go:build windows

package platform

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// FileLock prevents two gateway instances from fighting over the same ports
// and configuration files.
type FileLock struct {
	file *os.File
	over windows.Overlapped
}

// AcquireLock takes an exclusive, non-blocking lock on path.
func AcquireLock(path string) (*FileLock, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	lock := &FileLock{file: file}
	err = windows.LockFileEx(
		windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &lock.over,
	)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("another instance is already running (%s): %w", path, err)
	}
	_ = file.Truncate(0)
	_, _ = fmt.Fprintf(file, "%d\n", os.Getpid())
	_ = file.Sync()
	return lock, nil
}

// Release drops the lock.
func (l *FileLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &l.over)
	_ = l.file.Close()
	l.file = nil
}
