package sqlbackup_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlbackup"
	"github.com/aurimasniekis/go-x/sqlmigrate"
)

const day = 24 * time.Hour

// history makes backups "0" (oldest) to "4", one a day, and returns a
// manager whose clock reads one hour after the last.
func history(t *testing.T, dir string) (*sqlbackup.Manager, []string) {
	t.Helper()
	c := &clock{t: start}
	m := newManager(t, sqlbackup.WithClock(c.now))
	db := newNotes(t, filepath.Join(t.TempDir(), "app.db"))
	var paths []string
	for i := range 5 {
		c.t = start.Add(time.Duration(i) * day)
		path := filepath.Join(dir, strconv.Itoa(i)+".db")
		if _, err := m.Create(t.Context(), db, path, nil); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	c.t = c.t.Add(time.Hour)
	return m, paths
}

func TestPrune(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		policy sqlbackup.Retention
		want   []string // removed, newest first
	}{
		{name: "zero policy"},
		{name: "count", policy: sqlbackup.Retention{KeepLast: 2}, want: []string{"2.db", "1.db", "0.db"}},
		{name: "age", policy: sqlbackup.Retention{MaxAge: 2 * day}, want: []string{"2.db", "1.db", "0.db"}},
		{name: "newest survives age", policy: sqlbackup.Retention{MaxAge: time.Minute}, want: []string{"3.db", "2.db", "1.db", "0.db"}},
		{name: "count keeps old", policy: sqlbackup.Retention{KeepLast: 4, MaxAge: day}, want: []string{"0.db"}},
		{name: "age keeps many", policy: sqlbackup.Retention{KeepLast: 1, MaxAge: 4 * day}, want: []string{"0.db"}},
		{name: "other prefix", policy: sqlbackup.Retention{Prefix: "nightly", KeepLast: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			m, _ := history(t, dir)
			removed, err := m.Prune(t.Context(), dir, tt.policy)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range removed {
				got = append(got, filepath.Base(p))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("removed = %q, want %q", got, tt.want)
			}
			if n := len(list(t, dir)); n != 2*(5-len(tt.want)) {
				t.Errorf("%d files left", n)
			}
		})
	}
}

func TestPruneLeavesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m, paths := history(t, dir)
	// Backup 4 is damaged, 3 has no manifest, 2 has a broken one.
	put(t, paths[4], []byte("short"))
	if err := os.Remove(sqlbackup.ManifestPath(paths[3])); err != nil {
		t.Fatal(err)
	}
	put(t, sqlbackup.ManifestPath(paths[2]), []byte("{"))
	put(t, filepath.Join(dir, "app.db.pre-restore-x"), []byte("x"))

	removed, err := m.Prune(t.Context(), dir, sqlbackup.Retention{KeepLast: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{paths[0]}) {
		t.Errorf("removed = %q", removed)
	}
	if n := len(list(t, dir)); n != 8 {
		t.Errorf("%d files left: %q", n, list(t, dir))
	}
}

func TestPruneErrors(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	for _, r := range []sqlbackup.Retention{{KeepLast: -1}, {MaxAge: -1}} {
		if _, err := m.Prune(t.Context(), t.TempDir(), r); !errors.Is(err, sqlbackup.ErrInvalidOption) {
			t.Errorf("Prune(%+v) = %v", r, err)
		}
		hook := m.BeforeMigrate(nil, t.TempDir(), r)
		if err := hook(t.Context(), 1, 2); !errors.Is(err, sqlbackup.ErrInvalidOption) {
			t.Errorf("hook(%+v) = %v", r, err)
		}
	}
	missing := filepath.Join(t.TempDir(), "none")
	if got, err := m.List(t.Context(), missing); err != nil || got != nil {
		t.Errorf("List = %v, %v", got, err)
	}
	file := filepath.Join(t.TempDir(), "file")
	put(t, file, nil)
	if _, err := m.Prune(t.Context(), file, sqlbackup.Retention{KeepLast: 1}); err == nil {
		t.Error("Prune of a file succeeded")
	}
}

func TestBeforeMigrate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	backups := filepath.Join(dir, "backups")
	db := openDB(t, filepath.Join(dir, "app.db"))
	c := &clock{t: start}
	m := newManager(t, sqlbackup.WithClock(c.now))
	manual, err := m.CreateIn(t.Context(), db, backups, "", nil)
	if err != nil {
		t.Fatal(err)
	}

	var migrations []sqlmigrate.Migration
	for v := range 3 {
		c.t = c.t.Add(day)
		migrations = append(migrations, sqlmigrate.Migration{
			Version: int64(v + 1), Name: "step", SQL: "CREATE TABLE t" + strconv.Itoa(v) + " (id INTEGER)",
		})
		migrator, err := sqlmigrate.New(migrations,
			sqlmigrate.WithBeforeApply(m.BeforeMigrate(db, backups, sqlbackup.Retention{KeepLast: 2, Prefix: "ignored"})))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := migrator.Up(t.Context(), db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	all, err := m.List(t.Context(), backups)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[2].Path != manual.Path {
		t.Fatalf("backups = %+v", all)
	}
	newest := all[0].Manifest
	if newest.SchemaVersion != 2 || newest.Metadata["from_version"] != "2" || newest.Metadata["to_version"] != "3" {
		t.Errorf("newest = %+v", newest)
	}
}

func TestBeforeMigrateStopsMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := openDB(t, filepath.Join(dir, "app.db"))
	blocked := filepath.Join(dir, "file")
	put(t, blocked, nil)
	migrator, err := sqlmigrate.New(
		[]sqlmigrate.Migration{{Version: 1, Name: "step", SQL: "CREATE TABLE t (id INTEGER)"}},
		sqlmigrate.WithBeforeApply(newManager(t).BeforeMigrate(db, blocked, sqlbackup.Retention{})))
	if err != nil {
		t.Fatal(err)
	}
	res, err := migrator.Up(t.Context(), db.Write())
	if err == nil || len(res.Applied) != 0 {
		t.Errorf("Up = %+v, %v", res, err)
	}
}
