package gitexec_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/gitexec"
)

func TestClearStaleIndexLock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		setup   func(t *testing.T, dir string) // dir holds .git/
		age     time.Duration
		want    bool
		kept    bool // the lock file must still exist afterwards
		wantErr error
	}{
		{"old lock", func(t *testing.T, dir string) { t.Helper(); lock(t, dir, now.Add(-time.Hour)) }, time.Minute, true, false, nil},
		{"fresh lock", func(t *testing.T, dir string) { t.Helper(); lock(t, dir, now.Add(-time.Second)) }, time.Minute, false, true, nil},
		{"no lock", func(*testing.T, string) {}, time.Minute, false, false, nil},
		{"lock is a directory", func(t *testing.T, dir string) {
			t.Helper()
			if err := os.Mkdir(filepath.Join(dir, ".git", "index.lock"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, time.Minute, false, true, nil},
		{"lock is a symlink", func(t *testing.T, dir string) {
			t.Helper()
			other := filepath.Join(t.TempDir(), "other.lock")
			if err := os.WriteFile(other, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			old := now.Add(-time.Hour)
			_ = os.Chtimes(other, old, old)
			if err := os.Symlink(other, filepath.Join(dir, ".git", "index.lock")); err != nil {
				t.Fatal(err)
			}
		}, time.Minute, false, true, nil},
		{"zero minimum age", func(t *testing.T, dir string) { t.Helper(); lock(t, dir, now.Add(-time.Hour)) }, 0, false, true, gitexec.ErrInvalidArgument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g, err := gitexec.New("sh", gitexec.WithClock(func() time.Time { return now }))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = g.Close() }()
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
				t.Fatal(err)
			}
			tt.setup(t, dir)
			got, err := g.ClearStaleIndexLock(dir, tt.age)
			if !errors.Is(err, tt.wantErr) || got != tt.want {
				t.Fatalf("ClearStaleIndexLock = %v, %v; want %v, %v", got, err, tt.want, tt.wantErr)
			}
			_, statErr := os.Lstat(filepath.Join(dir, ".git", "index.lock"))
			if (statErr == nil) != tt.kept {
				t.Errorf("lock present = %v, want %v", statErr == nil, tt.kept)
			}
		})
	}
}

func lock(t *testing.T, dir string, mtime time.Time) {
	t.Helper()
	p := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// A symlinked .git is never followed: the lock of another repository stays.
func TestClearStaleIndexLockIgnoresSymlinkedGitDir(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	g, err := gitexec.New("sh", gitexec.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g.Close() }()
	victim := t.TempDir()
	if err := os.Mkdir(filepath.Join(victim, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock(t, victim, now.Add(-time.Hour))
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(victim, ".git"), filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
	if got, err := g.ClearStaleIndexLock(dir, time.Minute); got || err != nil {
		t.Fatalf("ClearStaleIndexLock = %v, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(victim, ".git", "index.lock")); err != nil {
		t.Errorf("another repository's lock was removed: %v", err)
	}
	if _, err := g.ClearStaleIndexLock(filepath.Join(dir, "missing"), time.Minute); err == nil {
		t.Error("a missing directory is an error")
	}
}
