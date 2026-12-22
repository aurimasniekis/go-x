package sqlbackup_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/sqlbackup"
)

// forbid takes all permissions of kind away from path until the test ends.
// Tests using it are skipped where permissions do not bind, as for root.
func forbid(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if os.Geteuid() <= 0 {
		t.Skip("file permissions do not bind this user")
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, fi.Mode().Perm()) })
}

func TestFileSystemFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		run  func(t *testing.T, m *sqlbackup.Manager, dir string) error
	}{
		{name: "create in read-only directory", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			db := newNotes(t, filepath.Join(t.TempDir(), "app.db"))
			forbid(t, dir, 0o500)
			_, err := m.Create(t.Context(), db, filepath.Join(dir, "copy.db"), nil)
			return err
		}},
		{name: "create below a file", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			put(t, filepath.Join(dir, "file"), nil)
			db := newNotes(t, filepath.Join(t.TempDir(), "app.db"))
			_, err := m.Create(t.Context(), db, filepath.Join(dir, "file", "copy.db"), nil)
			return err
		}},
		{name: "verify unreadable backup", run: func(t *testing.T, m *sqlbackup.Manager, _ string) error {
			t.Helper()
			path := backupOf(t, m)
			forbid(t, path, 0)
			_, err := m.Verify(t.Context(), path)
			return err
		}},
		{name: "list unreadable manifest directory", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			forbid(t, dir, 0)
			_, err := m.List(t.Context(), dir)
			return err
		}},
		{name: "prune in read-only directory", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			db := newNotes(t, filepath.Join(t.TempDir(), "app.db"))
			for range 2 {
				if _, err := m.CreateIn(t.Context(), db, dir, "", nil); err != nil {
					t.Fatal(err)
				}
			}
			forbid(t, dir, 0o500)
			_, err := m.Prune(t.Context(), dir, sqlbackup.Retention{KeepLast: 1})
			return err
		}},
		{name: "bundle into missing directory", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			_, err := m.Bundle(t.Context(), backupOf(t, m), filepath.Join(dir, "none", "out"))
			return err
		}},
		{name: "restore below a file", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			put(t, filepath.Join(dir, "file"), nil)
			_, err := m.RestoreBackup(t.Context(), backupOf(t, m), filepath.Join(dir, "file", "app.db"))
			return err
		}},
		{name: "restore into read-only directory", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			backup := backupOf(t, m)
			put(t, filepath.Join(dir, "app.db.lock"), nil)
			forbid(t, dir, 0o500)
			_, err := m.RestoreBackup(t.Context(), backup, filepath.Join(dir, "app.db"))
			return err
		}},
		{name: "restore over unreadable database", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			path := filepath.Join(dir, "app.db")
			put(t, path, []byte("content"))
			forbid(t, path, 0)
			_, err := m.RestoreBackup(t.Context(), backupOf(t, m), path)
			return err
		}},
		{name: "restore unreadable backup", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			backup := backupOf(t, m)
			forbid(t, backup, 0)
			_, err := m.RestoreBackup(t.Context(), backup, filepath.Join(dir, "app.db"))
			return err
		}},
		{name: "replace in read-only directory", run: func(t *testing.T, m *sqlbackup.Manager, dir string) error {
			t.Helper()
			bundle := bundleOf(t, m)
			keys := filepath.Join(dir, "keys")
			if err := os.Mkdir(keys, 0o700); err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(keys, "master"), []byte("current"))
			forbid(t, keys, 0o500)
			_, err := m.RestoreBundle(t.Context(), bundle, filepath.Join(dir, "app.db"))
			if got := string(read(t, filepath.Join(keys, "master"))); got != "current" {
				t.Errorf("key = %q", got)
			}
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := tt.run(t, newManager(t), t.TempDir()); err == nil {
				t.Error("succeeded")
			}
		})
	}
}
