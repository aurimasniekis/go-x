//go:build unix

package sqlitedb

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// fileLock is an exclusive flock(2) on an open file. flock locks belong to
// the open file description, so a second acquire in the same process fails
// too.
type fileLock struct{ f *os.File }

func acquireLock(path string, mode fs.FileMode) (*fileLock, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, mode)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: lock: %w", err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrLocked, path)
		}
		return nil, fmt.Errorf("sqlitedb: lock %s: %w", path, err)
	}
	return &fileLock{f: f}, nil
}

// release unlocks by closing the file; the lock file stays, so that a waiting
// process never locks a file that is about to be removed.
func (l *fileLock) release() error {
	if err := l.f.Close(); err != nil {
		return fmt.Errorf("sqlitedb: unlock: %w", err)
	}
	return nil
}
