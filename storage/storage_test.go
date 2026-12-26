package storage_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/storage"
)

// now is the time of the fixed clock of the tests.
var now = time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

func fixed() time.Time { return now }

func ago(d time.Duration) int64 { return now.Add(-d).UnixMilli() }

func exec(t *testing.T, db *sqlitedb.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, db *sqlitedb.DB, table string) int64 {
	t.Helper()
	var n int64
	if err := db.Read().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func newStorage(t *testing.T, db *sqlitedb.DB, dir string, src storage.Source, opts ...storage.Option) *storage.Storage {
	t.Helper()
	s, err := storage.New(db, dir, []storage.Category{{ID: "c", Title: "Category", Source: src}},
		append([]storage.Option{storage.WithClock(fixed)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// empty is a Source that holds nothing and, unlike source, records nothing.
type empty struct{}

func (empty) Usage(context.Context) (storage.Usage, error) { return storage.Usage{}, nil }

func (empty) Cleanup(context.Context, time.Time, bool) (storage.Result, error) {
	return storage.Result{}, nil
}

// source records what it was asked to clean up.
type source struct {
	usage  storage.Usage
	result storage.Result
	err    error
	before time.Time
}

func (s *source) Usage(context.Context) (storage.Usage, error) { return s.usage, s.err }

func (s *source) Cleanup(_ context.Context, before time.Time, _ bool) (storage.Result, error) {
	s.before = before
	return s.result, s.err
}

func TestNewInvalid(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	dir := t.TempDir()
	ok := storage.Table{Name: "jobs", TimeColumn: "done_at"}
	one := func(src storage.Source) []storage.Category { return []storage.Category{{ID: "a", Source: src}} }
	tests := []struct {
		name string
		db   *sqlitedb.DB
		dir  string
		cats []storage.Category
		opts []storage.Option
	}{
		{name: "nil clock", db: db, opts: []storage.Option{storage.WithClock(nil)}},
		{name: "no id", db: db, cats: []storage.Category{{Source: ok}}},
		{name: "twice", db: db, cats: []storage.Category{{ID: "a", Source: ok}, {ID: "a", Source: ok}}},
		{name: "negative min age", db: db, cats: []storage.Category{{ID: "a", MinAge: -1, Source: ok}}},
		{name: "no source", db: db, cats: one(nil)},
		{name: "table without db", cats: one(ok)},
		{name: "nil table", db: db, cats: one((*storage.Table)(nil))},
		{name: "table name", db: db, cats: one(storage.Table{Name: "jobs; DROP TABLE x", TimeColumn: "at"})},
		{name: "empty time column", db: db, cats: one(storage.Table{Name: "jobs"})},
		{name: "size column", db: db, cats: one(storage.Table{Name: "jobs", TimeColumn: "at", SizeColumns: []string{"a b"}})},
		{name: "files without dir", cats: one(storage.Files("logs", ".log"))},
		{name: "nil files", dir: dir, cats: one((*storage.FileSource)(nil))},
		{name: "path escape", dir: dir, cats: one(storage.Files("../x", ".log"))},
		{name: "absolute path", dir: dir, cats: one(storage.Files(dir, ".log"))},
		{name: "empty directory", dir: dir, cats: one(storage.Files("", ".log"))},
		{name: "empty suffix", dir: dir, cats: one(storage.Files(".", ""))},
		{name: "suffix with separator", dir: dir, cats: one(storage.Files(".", "a/b"))},
		{name: "negative keep", dir: dir, cats: one(storage.Files(".", ".log").KeepNewest(-1))},
		{name: "nil pruner", db: db, cats: one(storage.Pruned(ok, nil))},
		{name: "nil pruned", db: db, cats: one((*storage.PrunedSource)(nil))},
		{name: "pruned with where", db: db, cats: one(storage.Pruned(
			storage.Table{Name: "a", TimeColumn: "at", Where: "1"}, &pruner{}))},
		{name: "pruned without db", cats: one(storage.Pruned(ok, &pruner{}))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := storage.New(tt.db, tt.dir, tt.cats, tt.opts...)
			if !errors.Is(err, storage.ErrInvalidOption) || apperr.CodeOf(err) != apperr.CodeInvalid {
				t.Fatalf("New error = %v", err)
			}
		})
	}
}

func TestPointerSourcesAreBound(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	exec(t, db, "CREATE TABLE jobs (at INTEGER)")
	table := storage.Table{Name: "jobs", TimeColumn: "at"}
	files := storage.Files(".", ".log")
	pruned := storage.Pruned(table, &pruner{})
	s, err := storage.New(db, t.TempDir(), []storage.Category{
		{ID: "table", Source: &table},
		{ID: "files", Source: &files},
		{ID: "pruned", Source: &pruned},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.List(t.Context())
	if err != nil || len(got) != 3 {
		t.Fatalf("List = %v, %v", got, err)
	}
}

func TestUnboundSources(t *testing.T) {
	t.Parallel()
	for name, src := range map[string]storage.Source{
		"table":  storage.Table{},
		"files":  storage.Files(".", ".log"),
		"pruned": storage.Pruned(storage.Table{}, nil),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := src.Usage(t.Context()); !errors.Is(err, storage.ErrInvalidOption) {
				t.Errorf("Usage error = %v", err)
			}
			if _, err := src.Cleanup(t.Context(), now, true); !errors.Is(err, storage.ErrInvalidOption) {
				t.Errorf("Cleanup error = %v", err)
			}
		})
	}
}

func TestAges(t *testing.T) {
	t.Parallel()
	src := empty{}
	s, err := storage.New(nil, "", []storage.Category{
		{ID: "min", MinAge: 7 * day, Source: src},
		{ID: "any", Source: src},
	}, storage.WithClock(fixed), nil)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		id   string
		age  time.Duration
		want error
	}{
		{name: "zero", id: "any", age: 0, want: storage.ErrTooRecent},
		{name: "negative", id: "any", age: -day, want: storage.ErrTooRecent},
		{name: "positive", id: "any", age: time.Second},
		{name: "below minimum", id: "min", age: 7*day - 1, want: storage.ErrTooRecent},
		{name: "minimum", id: "min", age: 7 * day},
		{name: "unknown", id: "nope", age: day, want: storage.ErrUnknownCategory},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.Cleanup(t.Context(), tt.id, tt.age, true)
			if !errors.Is(err, tt.want) {
				t.Errorf("Cleanup error = %v, want %v", err, tt.want)
			}
			_, err = s.CleanupBefore(t.Context(), tt.id, now.Add(-tt.age), true)
			if !errors.Is(err, tt.want) {
				t.Errorf("CleanupBefore error = %v, want %v", err, tt.want)
			}
		})
	}
	_, err = s.Cleanup(t.Context(), "nope", day, true)
	if apperr.CodeOf(err) != apperr.CodeNotFound {
		t.Errorf("code = %v", apperr.CodeOf(err))
	}
	_, err = s.Cleanup(t.Context(), "any", 0, true)
	if apperr.CodeOf(err) != apperr.CodeInvalid {
		t.Errorf("code = %v", apperr.CodeOf(err))
	}
}

func TestCustomSource(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	src := &source{usage: storage.Usage{Count: 3}, result: storage.Result{Count: 2}}
	s := newStorage(t, nil, "", src)

	list, err := s.List(t.Context())
	if err != nil || len(list) != 1 || list[0].ID != "c" || list[0].Title != "Category" || list[0].Count != 3 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	// The cutoff is rounded down to a millisecond.
	res, err := s.CleanupBefore(t.Context(), "c", now.Add(-time.Hour+time.Microsecond), true)
	want := storage.Result{Count: 2, Before: now.Add(-time.Hour), DryRun: true}
	if err != nil || res != want || !src.before.Equal(want.Before) {
		t.Fatalf("CleanupBefore = %+v, %v", res, err)
	}

	src.err = boom
	if _, err := s.List(t.Context()); !errors.Is(err, boom) {
		t.Errorf("List error = %v", err)
	}
	res, err = s.Cleanup(t.Context(), "c", day, false)
	if !errors.Is(err, boom) || res.Count != 2 || res.DryRun || !res.Before.Equal(now.Add(-day)) {
		t.Errorf("Cleanup = %+v, %v", res, err)
	}
}

func writeFile(t *testing.T, path, content string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
		t.Fatal(err)
	}
}
