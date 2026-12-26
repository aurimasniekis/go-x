package storage_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/storage"
)

// today is the fixed time of the examples.
var today = time.Date(2030, 6, 15, 12, 0, 0, 0, time.UTC)

// exampleData creates a data directory with a database that holds three jobs
// and two log files. The returned function removes it.
func exampleData() (*sqlitedb.DB, string, func()) {
	dir, err := os.MkdirTemp("", "storage-example")
	check(err)
	ctx := context.Background()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	check(err)
	_, err = db.Write().ExecContext(ctx, "CREATE TABLE jobs (state TEXT, payload TEXT, finished_at INTEGER)")
	check(err)
	for _, j := range []struct {
		state string
		days  int
	}{{"done", 60}, {"running", 60}, {"done", 1}} {
		_, err = db.Write().ExecContext(ctx, "INSERT INTO jobs VALUES (?, 'payload', ?)",
			j.state, today.AddDate(0, 0, -j.days).UnixMilli())
		check(err)
	}
	check(os.Mkdir(filepath.Join(dir, "logs"), 0o750))
	for name, days := range map[string]int{"old.log": 60, "new.log": 1} {
		path := filepath.Join(dir, "logs", name)
		check(os.WriteFile(path, []byte("line\n"), 0o600))
		check(os.Chtimes(path, today, today.AddDate(0, 0, -days)))
	}
	return db, dir, func() { _ = db.Close(); _ = os.RemoveAll(dir) }
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func clock() storage.Option { return storage.WithClock(func() time.Time { return today }) }

// Report what is stored, preview a cleanup, then confirm it: the confirmation
// passes the preview's cutoff back, so it removes what was shown even if the
// person takes an hour to click.
func Example() {
	db, dir, cleanup := exampleData()
	defer cleanup()
	ctx := context.Background()

	s, err := storage.New(db, dir, []storage.Category{
		{
			ID: "jobs", Title: "Finished jobs", MinAge: 7 * 24 * time.Hour,
			Source: storage.Table{
				Name: "jobs", TimeColumn: "finished_at", SizeColumns: []string{"payload"},
				Where: "state IN ('done', 'failed')",
			},
		},
		{ID: "logs", Title: "Logs", Source: storage.Files("logs", ".log")},
	}, clock())
	check(err)

	list, err := s.List(ctx)
	check(err)
	for _, c := range list {
		fmt.Printf("%s: %d, %d bytes\n", c.Title, c.Count, c.Bytes)
	}

	preview, err := s.Cleanup(ctx, "jobs", 30*24*time.Hour, true)
	check(err)
	fmt.Println("would remove:", preview.Count)

	done, err := s.CleanupBefore(ctx, "jobs", preview.Before, false)
	check(err)
	fmt.Println("removed:", done.Count)
	// Output:
	// Finished jobs: 3, 21 bytes
	// Logs: 2, 10 bytes
	// would remove: 1
	// removed: 1
}

// Files covers the files with a suffix in one directory below the one given
// to New.
func ExampleFiles() {
	db, dir, cleanup := exampleData()
	defer cleanup()
	s, err := storage.New(db, dir, []storage.Category{
		{ID: "logs", Source: storage.Files("logs", ".log")},
	}, clock())
	check(err)

	res, err := s.Cleanup(context.Background(), "logs", 30*24*time.Hour, false)
	check(err)
	fmt.Println(res.Count, "file,", res.Bytes, "bytes")
	// Output: 1 file, 5 bytes
}

// KeepNewest protects the newest files from an age cleanup, so it cannot
// empty the directory: both logs are old enough here, and one stays.
func ExampleFileSource_KeepNewest() {
	db, dir, cleanup := exampleData()
	defer cleanup()
	s, err := storage.New(db, dir, []storage.Category{
		{ID: "logs", Source: storage.Files("logs", ".log").KeepNewest(1)},
	}, clock())
	check(err)

	res, err := s.Cleanup(context.Background(), "logs", time.Hour, false)
	check(err)
	fmt.Println("removed:", res.Count)
	// Output: removed: 1
}

// An age below the category's MinAge is refused.
func ExampleStorage_Cleanup() {
	db, dir, cleanup := exampleData()
	defer cleanup()
	s, err := storage.New(db, dir, []storage.Category{
		{ID: "logs", MinAge: 24 * time.Hour, Source: storage.Files("logs", ".log")},
	}, clock())
	check(err)

	_, err = s.Cleanup(context.Background(), "logs", time.Hour, false)
	fmt.Println(errors.Is(err, storage.ErrTooRecent))
	// Output: true
}

// Pruned cleans up the tamper-evident audit log through its own Prune, which
// keeps the chain verifiable.
func ExamplePruned() {
	db, dir, cleanup := exampleData()
	defer cleanup()
	ctx := context.Background()
	log, err := auditchain.New(ctx, db)
	check(err)
	for _, days := range []int{90, 1} {
		check(log.Write(ctx, audit.Event{
			Action: "user.login", Time: today.AddDate(0, 0, -days),
			Actor: audit.Actor{Kind: audit.KindUser, ID: "alice"},
		}))
	}

	s, err := storage.New(db, dir, []storage.Category{{
		ID: "audit", Title: "Audit log", MinAge: 30 * 24 * time.Hour,
		Source: storage.Pruned(storage.Table{
			Name: "audit_events", TimeColumn: "at", SizeColumns: []string{"action", "details"},
		}, log),
	}}, clock())
	check(err)

	res, err := s.Cleanup(ctx, "audit", 60*24*time.Hour, false)
	check(err)
	verified, err := log.Verify(ctx)
	check(err)
	fmt.Println("removed:", res.Count, "chain ok:", verified.OK)
	// Output: removed: 1 chain ok: true
}

// requests is a Source with deletion rules of its own.
type requests struct{ times []time.Time }

func (r *requests) Usage(context.Context) (storage.Usage, error) {
	return storage.Usage{Count: int64(len(r.times))}, nil
}

func (r *requests) Cleanup(_ context.Context, before time.Time, dryRun bool) (storage.Result, error) {
	var keep []time.Time
	for _, t := range r.times {
		if !t.Before(before) {
			keep = append(keep, t)
		}
	}
	res := storage.Result{Count: int64(len(r.times) - len(keep))}
	if !dryRun {
		r.times = keep
	}
	return res, nil
}

// Any type with Usage and Cleanup is a category, for example a module with
// its own Purge method.
func ExampleSource() {
	src := &requests{times: []time.Time{today.AddDate(0, 0, -10), today}}
	s, err := storage.New(nil, "", []storage.Category{{ID: "requests", Source: src}}, clock())
	check(err)

	res, err := s.Cleanup(context.Background(), "requests", 24*time.Hour, false)
	check(err)
	fmt.Println("removed:", res.Count)
	// Output: removed: 1
}
