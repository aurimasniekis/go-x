package sqlbackup_test

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/sqlbackup"
)

func TestOptions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := newNotes(t, filepath.Join(dir, "app.db"))
	var log bytes.Buffer
	m := newManager(t, sqlbackup.WithFileMode(0o640), sqlbackup.WithLogger(slog.New(slog.NewTextHandler(&log, nil))), nil)
	dst := filepath.Join(dir, "copy.db")
	if _, err := m.Create(t.Context(), db, dst, nil); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(sqlbackup.ManifestPath(dst))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("manifest mode = %v", fi.Mode())
	}
	if !strings.Contains(log.String(), "backup written") {
		t.Errorf("log = %q", log.String())
	}
	other := newManager(t, sqlbackup.WithDriver("no-such-driver"))
	if _, err := other.Verify(t.Context(), dst); err == nil {
		t.Error("Verify with an unknown driver succeeded")
	}
}

// TestConcurrent runs backups and pruning at once for the race detector.
func TestConcurrent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := newNotes(t, filepath.Join(dir, "app.db"))
	m := newManager(t)
	backups := filepath.Join(dir, "backups")
	for i := range 6 {
		t.Run("worker"+string(rune('a'+i)), func(t *testing.T) {
			t.Parallel()
			if _, err := m.CreateIn(t.Context(), db, backups, "", nil); err != nil {
				t.Error(err)
			}
			if _, err := m.List(t.Context(), backups); err != nil {
				t.Error(err)
			}
		})
	}
}
