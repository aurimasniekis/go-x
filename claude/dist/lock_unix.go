//go:build unix

package dist

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// tryLockFile takes an exclusive flock on path without waiting; ok is false when another process holds it.
func tryLockFile(path string) (unlock func(), ok bool, err error) {
	return tryFlock(path, syscall.LOCK_EX)
}

// tryLockShared takes a shared flock on path without waiting; ok is false when another process holds it exclusively.
// Any number of processes may hold it shared at once.
func tryLockShared(path string) (unlock func(), ok bool, err error) {
	return tryFlock(path, syscall.LOCK_SH)
}

func tryFlock(path string, how int) (unlock func(), ok bool, err error) {
	// O_NOFOLLOW: a link planted at the lock's name is refused, never followed to create or lock another file.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("dist: open lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("dist: lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, true, nil
}

// ownedByMe reports whether fi belongs to the effective user.
func ownedByMe(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int64(st.Uid) == int64(os.Geteuid())
}
