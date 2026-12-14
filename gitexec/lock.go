package gitexec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

// ClearStaleIndexLock removes dir's .git/index.lock when it is a regular
// file at least minAge old, and reports whether it did. It is the backstop
// for a git that was killed in the middle of a write (see [WithKillDelay]):
// the leftover lock makes every later git in the checkout fail.
//
// Only call it when nothing can hold the lock: no git of yours runs in dir
// and the untrusted party is not running git there. A lock younger than
// minAge, a directory without a .git folder, or no lock at all is not an
// error: it returns false. minAge must be positive, otherwise it returns
// [ErrInvalidArgument]. Age is measured with the clock of [WithClock].
//
// The files are reached through [os.Root] and every component is looked at
// without following links: a symlinked .git or index.lock is left alone, so
// it can never remove another repository's lock. Only a checkout with its
// own .git directory is handled, not a linked worktree. It does local file
// I/O only and takes no context.
func (g *Git) ClearStaleIndexLock(dir string, minAge time.Duration) (bool, error) {
	if dir == "" || minAge <= 0 {
		return false, fmt.Errorf("%w: directory is empty or minimum age is not positive", ErrInvalidArgument)
	}
	top, err := os.OpenRoot(dir)
	if err != nil {
		return false, fmt.Errorf("gitexec: %w", err)
	}
	defer func() { _ = top.Close() }()
	if fi, err := top.Lstat(".git"); err != nil || !fi.IsDir() {
		return false, nil
	}
	root, err := top.OpenRoot(".git")
	if err != nil {
		return false, fmt.Errorf("gitexec: %w", err)
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat("index.lock")
	if err != nil || !fi.Mode().IsRegular() || g.now().Sub(fi.ModTime()) < minAge {
		return false, nil
	}
	if err := root.Remove("index.lock"); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("gitexec: %w", err)
	}
	return true, nil
}
