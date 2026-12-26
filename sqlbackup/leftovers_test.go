//go:build unix

package sqlbackup_test

import (
	"bytes"
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/fsguard"
	"github.com/aurimasniekis/go-x/sqlbackup"
)

// setTime sets the modification time of path and everything below it, the
// deepest first.
func setTime(tb testing.TB, path string, at time.Time) {
	tb.Helper()
	var paths []string
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type()&fs.ModeSymlink == 0 {
			paths = append(paths, p)
		}
		return err
	})
	if err != nil {
		tb.Fatal(err)
	}
	for _, p := range slices.Backward(paths) {
		if err := os.Chtimes(p, at, at); err != nil {
			tb.Fatal(err)
		}
	}
}

// staging makes a directory like the one a crash leaves, last written age
// before start.
func staging(tb testing.TB, dir, name string, age time.Duration) string {
	tb.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Join(path, "files"), 0o700); err != nil {
		tb.Fatal(err)
	}
	put(tb, filepath.Join(path, "database"), []byte("half"))
	put(tb, filepath.Join(path, "files", "0"), []byte("extra"))
	setTime(tb, path, start.Add(-age))
	return path
}

func gone(tb testing.TB, path string) bool {
	tb.Helper()
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}

func TestRemoveLeftovers(t *testing.T) {
	t.Parallel()
	const old = 2 * day
	tests := []struct {
		name    string
		make    func(t *testing.T, dir string) string // returns what to look at
		removed bool
	}{
		{name: "old leftover", removed: true, make: func(t *testing.T, dir string) string {
			t.Helper()
			return staging(t, dir, ".partial-123", old)
		}},
		{name: "old empty leftover", removed: true, make: func(t *testing.T, dir string) string {
			t.Helper()
			path := filepath.Join(dir, ".partial-5")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			setTime(t, path, start.Add(-old))
			return path
		}},
		{name: "fresh leftover", make: func(t *testing.T, dir string) string {
			t.Helper()
			return staging(t, dir, ".partial-123", time.Hour)
		}},
		{name: "old directory, recent file", make: func(t *testing.T, dir string) string {
			t.Helper()
			path := staging(t, dir, ".partial-123", old)
			setTime(t, filepath.Join(path, "database"), start.Add(-time.Minute))
			return path
		}},
		{name: "old directory, recent nested file", make: func(t *testing.T, dir string) string {
			t.Helper()
			path := staging(t, dir, ".partial-123", old)
			setTime(t, filepath.Join(path, "files", "0"), start.Add(-time.Minute))
			return path
		}},
		{name: "locked by a writer", make: func(t *testing.T, dir string) string {
			t.Helper()
			path := staging(t, dir, ".partial-123", old)
			lock, err := fsguard.AcquireLock(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
			return path
		}},
		{name: "symbolic link", make: func(t *testing.T, dir string) string {
			t.Helper()
			target := staging(t, t.TempDir(), ".partial-1", old)
			link := filepath.Join(dir, ".partial-123")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if gone(t, link) || gone(t, filepath.Join(target, "database")) {
					t.Error("the link or its target was touched")
				}
			})
			return target
		}},
		{name: "other suffix", make: func(t *testing.T, dir string) string {
			t.Helper()
			return staging(t, dir, ".partial-123.keep", old)
		}},
		{name: "no suffix", make: func(t *testing.T, dir string) string {
			t.Helper()
			return staging(t, dir, ".partial-", old)
		}},
		{name: "other start", make: func(t *testing.T, dir string) string {
			t.Helper()
			return staging(t, dir, "x.partial-123", old)
		}},
		{name: "restore directory", make: func(t *testing.T, dir string) string {
			t.Helper()
			return staging(t, dir, ".restore-123", old)
		}},
		{name: "file", make: func(t *testing.T, dir string) string {
			t.Helper()
			path := filepath.Join(dir, ".partial-123")
			put(t, path, nil)
			setTime(t, path, start.Add(-old))
			return path
		}},
		{name: "below a subdirectory", make: func(t *testing.T, dir string) string {
			t.Helper()
			return staging(t, filepath.Join(dir, "sub"), ".partial-123", old)
		}},
	}
	calls := map[string]func(t *testing.T, m *sqlbackup.Manager, dir string) error{
		"Prune": func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			_, err := m.Prune(t.Context(), dir, sqlbackup.Retention{})
			return err
		},
		"CreateIn": func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			db := newNotes(t, filepath.Join(t.TempDir(), "app.db"))
			_, err := m.CreateIn(t.Context(), db, dir, "", nil)
			return err
		},
	}
	for call, run := range calls {
		for _, tt := range tests {
			t.Run(call+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				path := tt.make(t, dir)
				if err := run(t, newManager(t), dir); err != nil {
					t.Fatal(err)
				}
				if got := gone(t, path); got != tt.removed {
					t.Errorf("removed = %v, want %v", got, tt.removed)
				}
			})
		}
	}
}

func TestCreateInKeepsBackupBeingWritten(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := newNotes(t, filepath.Join(t.TempDir(), "app.db"), "one")
	m := newManager(t)
	// While the snapshot runs, everything in its directory looks old, and
	// another manager tidies up.
	slow := sourceFunc(func(ctx context.Context, dst string) error {
		if err := db.Snapshot(ctx, dst); err != nil {
			return err
		}
		setTime(t, filepath.Dir(dst), start.Add(-30*day))
		if _, err := newManager(t).Prune(ctx, dir, sqlbackup.Retention{}); err != nil {
			return err
		}
		if gone(t, dst) {
			t.Error("a backup being written was removed")
		}
		return nil
	})
	b, err := m.CreateIn(t.Context(), slow, dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Verify(t.Context(), b.Path); err != nil {
		t.Fatal(err)
	}
}

func TestLeftoverRemovedByAnotherCleanup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := staging(t, dir, ".partial-123", 2*day)
	// The clock is read after the age of the directory and before its lock is
	// taken: the moment for another cleanup to get there first.
	m := newManager(t, sqlbackup.WithClock(func() time.Time {
		if err := os.RemoveAll(path); err != nil {
			t.Error(err)
		}
		return start
	}))
	if _, err := m.Prune(t.Context(), dir, sqlbackup.Retention{}); err != nil {
		t.Fatal(err)
	}
	if got := list(t, dir); len(got) != 0 {
		t.Errorf("left behind %q", got)
	}
}

func TestLeftoverThatCannotBeRemoved(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := staging(t, dir, ".partial-123", 2*day)
	forbid(t, path, 0o500)
	var log bytes.Buffer
	m := newManager(t, sqlbackup.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	db := newNotes(t, filepath.Join(t.TempDir(), "app.db"))

	if _, err := m.CreateIn(t.Context(), db, dir, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Prune(t.Context(), dir, sqlbackup.Retention{KeepLast: 1}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "remove leftover") || !strings.Contains(log.String(), path) {
		t.Errorf("log = %q", log.String())
	}
}

func TestBundleAndRestoreRemoveLeftovers(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	backup := backupOf(t, m, "one")
	out, data := t.TempDir(), t.TempDir()
	partial := staging(t, out, ".partial-1", 2*day)
	restore := staging(t, data, ".restore-2", 2*day)
	fresh := staging(t, data, ".restore-3", time.Hour)
	other := staging(t, data, ".partial-4", 2*day)

	if _, err := m.Bundle(t.Context(), backup, filepath.Join(out, "app.bundle")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RestoreBundle(t.Context(), filepath.Join(out, "app.bundle"), filepath.Join(data, "app.db")); err != nil {
		t.Fatal(err)
	}
	if !gone(t, partial) || !gone(t, restore) {
		t.Errorf("leftovers stayed: %q %q", list(t, out), list(t, data))
	}
	if gone(t, fresh) || gone(t, other) {
		t.Errorf("removed too much: %q", list(t, data))
	}
}
