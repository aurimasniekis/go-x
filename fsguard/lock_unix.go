//go:build unix

package fsguard

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// AcquireLock takes a non-blocking exclusive flock on path and returns the
// held lock. A regular file is created (0600) when missing and receives the
// holder's PID, so a contender can name it; an existing directory is locked
// as is (opened without following symlinks), which lets a lock survive the
// directory being renamed. Local file I/O only, so it takes no context.
//
// When another holder has the lock the error is a [*LockedError] (matching
// [ErrLocked]) carrying the holder's PID. Any other failure is wrapped with
// the operation. Locks do not nest: a second AcquireLock on the same path
// from the same process also fails with [ErrLocked], because each call opens
// its own file description.
func AcquireLock(path string) (*Lock, error) {
	isDir := false
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		isDir = true
	}
	var f *os.File
	var err error
	if isDir {
		f, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	} else {
		f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	}
	if err != nil {
		return nil, fmt.Errorf("fsguard: open lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &LockedError{Path: path, PID: readPID(path, isDir)}
		}
		return nil, fmt.Errorf("fsguard: lock %s: %w", path, err)
	}
	if !isDir {
		if err := f.Truncate(0); err == nil {
			_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
		}
	}
	return &Lock{f: f, path: path}, nil
}

func readPID(path string, isDir bool) int {
	if isDir {
		return 0
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid < 0 {
		return 0
	}
	return pid
}

// Close releases the lock and closes its file. The lock file is left in
// place (removing it would race with a contender). Close on a nil or already
// closed Lock returns nil.
func (l *Lock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	err := l.f.Close()
	l.f = nil
	if err != nil {
		return fmt.Errorf("fsguard: close lock %s: %w", l.path, err)
	}
	return nil
}
