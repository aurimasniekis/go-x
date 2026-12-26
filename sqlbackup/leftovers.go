package sqlbackup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/fsguard"
)

const (
	// partialPrefix starts the name of the directory a backup or bundle is
	// written in.
	partialPrefix = ".partial-"
	// leftoverAge is how long nothing in a staging directory must have been
	// written before it counts as left behind by a crash.
	leftoverAge = 24 * time.Hour
)

// newStaging makes a staging directory in dir, named prefix and a random
// number, and locks it so that removeLeftovers, in this or another process,
// leaves it alone. done removes it; the lock ends with done or with the
// process.
func (m *Manager) newStaging(ctx context.Context, dir, prefix string) (staging string, done func(), err error) {
	staging, err = os.MkdirTemp(dir, prefix+"*")
	if err != nil {
		return "", nil, fmt.Errorf("sqlbackup: %w", err)
	}
	// Where the lock cannot be taken, removeLeftovers cannot take it either
	// and keeps the directory, so the work goes on without it.
	lock, err := fsguard.AcquireLock(staging)
	if err != nil && !errors.Is(err, fsguard.ErrUnsupported) {
		m.log().WarnContext(ctx, "sqlbackup: lock staging directory", "path", staging, "error", err)
	}
	return staging, func() {
		_ = os.RemoveAll(staging)
		_ = lock.Close()
	}, nil
}

// removeLeftovers removes the staging directories with prefix that crashed
// processes left in dir. A directory goes only when nothing in it was written
// for leftoverAge and its lock is free. Failures are only logged.
func (m *Manager) removeLeftovers(ctx context.Context, dir, prefix string) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		m.log().WarnContext(ctx, "sqlbackup: look for leftovers", "dir", dir, "error", err)
		return
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			return
		}
		// IsDir is false for a symbolic link.
		if !e.IsDir() || !isStagingName(e.Name(), prefix) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if err := m.removeLeftover(ctx, path); err != nil {
			m.log().WarnContext(ctx, "sqlbackup: remove leftover", "path", path, "error", err)
		}
	}
}

func (m *Manager) removeLeftover(ctx context.Context, path string) error {
	// A zero time means that the directory is gone. The age is checked first: a directory that was just made may not be
	// locked yet, and its owner must be able to lock it.
	written, err := lastWrite(path)
	if err != nil || written.IsZero() || m.time().Sub(written) <= leftoverAge {
		return err
	}
	lock, err := fsguard.AcquireLock(path)
	switch {
	case errors.Is(err, fsguard.ErrLocked):
		return nil // still being written
	case errors.Is(err, fsguard.ErrUnsupported):
		return nil // no way to tell, so it stays
	case err != nil:
		return fmt.Errorf("sqlbackup: %w", err)
	}
	defer func() { _ = lock.Close() }()
	// If another cleanup removed the directory meanwhile, AcquireLock made a
	// file in its place, which RemoveAll takes away again.
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	m.log().InfoContext(ctx, "sqlbackup: leftover removed", "path", path)
	return nil
}

// isStagingName reports whether name is one newStaging makes with prefix:
// os.MkdirTemp adds decimal digits.
func isStagingName(name, prefix string) bool {
	digits, ok := strings.CutPrefix(name, prefix)
	return ok && digits != "" && strings.Trim(digits, "0123456789") == ""
}

// lastWrite returns the latest modification time of dir and everything below
// it, without following links. The time of dir alone does not change while a
// file in it grows. What disappears while looking is skipped.
func lastWrite(dir string) (time.Time, error) {
	var last time.Time
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		var fi fs.FileInfo
		if err == nil {
			fi, err = d.Info()
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return fmt.Errorf("walk: %w", err)
		}
		if fi.ModTime().After(last) {
			last = fi.ModTime()
		}
		return nil
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("sqlbackup: %w", err)
	}
	return last, nil
}
