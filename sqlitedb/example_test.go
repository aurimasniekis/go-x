package sqlitedb_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// exampleDir returns a fresh directory for an example database.
func exampleDir() string {
	dir, err := os.MkdirTemp("", "sqlitedb-example")
	if err != nil {
		panic(err)
	}
	return dir
}

// Open a database, create a table, write in a transaction and read it back.
// The driver is registered by the blank import of modernc.org/sqlite; any
// database/sql SQLite driver works.
func Example() {
	dir := exampleDir()
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()

	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()

	// Schema changes go straight to the writer pool.
	if _, err := db.Write().ExecContext(ctx,
		"CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL, created_at INTEGER NOT NULL)"); err != nil {
		fmt.Println(err)
		return
	}

	err = db.Tx(ctx, "notes.add", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO notes (body, created_at) VALUES (?, ?)", "hello", tx.NowMillis())
		return err
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	var body string
	if err := db.Read().QueryRowContext(ctx, "SELECT body FROM notes").Scan(&body); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(body)
	// Output: hello
}

// Choose durability and pool sizes with options. SynchronousFull makes every
// commit survive power loss; WithLock keeps a second process away.
func ExampleOpen() {
	dir := exampleDir()
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()

	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "ledger.db"),
		sqlitedb.WithSynchronous(sqlitedb.SynchronousFull),
		sqlitedb.WithReaders(2),
		sqlitedb.WithBusyTimeout(2*time.Second),
		sqlitedb.WithLock(),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()

	_, err = sqlitedb.Open(ctx, filepath.Join(dir, "ledger.db"), sqlitedb.WithLock())
	fmt.Println(errors.Is(err, sqlitedb.ErrLocked))

	var sync int
	_ = db.Write().QueryRowContext(ctx, "PRAGMA synchronous").Scan(&sync)
	fmt.Println("synchronous:", sync)
	// Output:
	// true
	// synchronous: 2
}

// Tx retries on SQLITE_BUSY, so the function may run more than once: keep
// side effects in AfterCommit, which runs only once the data is committed.
// A returned error rolls the transaction back and comes back unchanged.
func ExampleDB_Tx() {
	dir := exampleDir()
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()

	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	_, _ = db.Write().ExecContext(ctx, "CREATE TABLE users (email TEXT PRIMARY KEY)")

	add := func(email string) error {
		return db.Tx(ctx, "users.add", func(tx *sqlitedb.Tx) error {
			if _, err := tx.ExecContext(ctx, "INSERT INTO users (email) VALUES (?)", email); err != nil {
				return err
			}
			tx.AfterCommit(func() { fmt.Println("welcome mail queued for", email) })
			return nil
		})
	}

	_ = add("ada@example.com")
	err = add("ada@example.com")
	fmt.Println("duplicate:", sqlitedb.IsConstraint(err))
	// Output:
	// welcome mail queued for ada@example.com
	// duplicate: true
}

// ReadTx gives several queries the same snapshot, even while writers commit.
func ExampleDB_ReadTx() {
	dir := exampleDir()
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()

	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	_, _ = db.Write().ExecContext(ctx, "CREATE TABLE items (n INTEGER)")
	_, _ = db.Write().ExecContext(ctx, "INSERT INTO items VALUES (1), (2)")

	err = db.ReadTx(ctx, "items.report", func(tx *sqlitedb.Tx) error {
		var before, after int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM items").Scan(&before); err != nil {
			return err
		}
		// Committed by the writer meanwhile, invisible to this snapshot.
		_, _ = db.Write().ExecContext(ctx, "INSERT INTO items VALUES (3)")
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM items").Scan(&after); err != nil {
			return err
		}
		fmt.Println(before, after)
		return nil
	})
	if err != nil {
		fmt.Println(err)
	}
	// Output: 2 2
}

// Snapshot writes a compact, consistent copy for backups while the database
// stays in use.
func ExampleDB_Snapshot() {
	dir := exampleDir()
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()

	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	_, _ = db.Write().ExecContext(ctx, "CREATE TABLE t (v TEXT)")
	_, _ = db.Write().ExecContext(ctx, "INSERT INTO t VALUES ('kept')")

	backup := filepath.Join(dir, "backups", "app-1.db")
	if err := db.Snapshot(ctx, backup); err != nil {
		fmt.Println(err)
		return
	}

	copyDB, err := sqlitedb.Open(ctx, backup)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = copyDB.Close() }()
	var v string
	_ = copyDB.Read().QueryRowContext(ctx, "SELECT v FROM t").Scan(&v)
	fmt.Println(v)
	// Output: kept
}

// Store times as INTEGER Unix milliseconds in UTC and convert them back with
// FromMillis.
func ExampleFromMillis() {
	t := time.Date(2026, 3, 1, 12, 30, 0, 123456789, time.UTC)
	ms := sqlitedb.Millis(t)
	fmt.Println(ms)
	fmt.Println(sqlitedb.FromMillis(ms).Format(time.RFC3339Nano))
	// Output:
	// 1772368200123
	// 2026-03-01T12:30:00.123Z
}

// A store module installs its table with EnsureTable and lets apps that copy
// the SQL into their own migrations check it with VerifyTable.
func ExampleEnsureTable() {
	ctx := context.Background()
	dir := exampleDir()
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		panic(err)
	}
	defer func() { _ = db.Close() }()

	want := []sqlitedb.Column{
		{Name: "id", Type: "TEXT", PK: 1},
		{Name: "created_at", Type: "INTEGER", NotNull: true},
	}
	const ddl = "CREATE TABLE IF NOT EXISTS jobs (id TEXT PRIMARY KEY, created_at INTEGER NOT NULL) STRICT"
	err = db.Tx(ctx, "jobs.install", func(tx *sqlitedb.Tx) error {
		return sqlitedb.EnsureTable(ctx, tx, "jobs", ddl, want)
	})
	fmt.Println("install:", err)

	// An existing table with other columns is reported, not silently kept.
	other := []sqlitedb.Column{want[0], {Name: "created_us", Type: "INTEGER", NotNull: true}}
	err = sqlitedb.VerifyTable(ctx, db.Read(), "jobs", other)
	fmt.Println(errors.Is(err, sqlitedb.ErrSchemaMismatch))
	fmt.Println(err)
	// Output:
	// install: <nil>
	// true
	// sqlitedb: table columns do not match: table "jobs": missing column created_us (INTEGER NOT NULL); unexpected column created_at
}

// WithObserver receives every transaction's timings, for metrics or logs.
func ExampleWithObserver() {
	dir := exampleDir()
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()

	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"),
		sqlitedb.WithObserver(func(i sqlitedb.TxInfo) {
			fmt.Printf("%s: attempts=%d failed=%v\n", i.Name, i.Attempts, i.Err != nil)
		}))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()

	_ = db.Tx(ctx, "noop", func(*sqlitedb.Tx) error { return nil })
	_ = db.Tx(ctx, "broken", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO missing VALUES (1)")
		return err
	})
	// Output:
	// noop: attempts=1 failed=false
	// broken: attempts=1 failed=true
}

// Track storage health for a readiness check. A full disk degrades it, and
// AcceptsWrites stays false until the space probe commits. NewHealth is for
// tracking by hand; a DB has its own tracker, DB.Health, fed by its write
// transactions.
func ExampleHealth() {
	ctx := context.Background()
	spaceBack := false
	h := sqlitedb.NewHealth(sqlitedb.WithSpaceProbe(func(context.Context) error {
		if !spaceBack {
			return errors.New("still full")
		}
		return nil
	}))

	h.Observe(nil)
	fmt.Println(h.Status().State)

	// An error from a write transaction, as the driver reports a full disk.
	h.Observe(fullError{})
	fmt.Println(h.Status().State, h.Status().Reason, h.AcceptsWrites(ctx))

	spaceBack = true
	fmt.Println(h.AcceptsWrites(ctx), h.Status().State)
	// Output:
	// ok
	// degraded database disk full false
	// true ok
}

// fullError is SQLITE_FULL as a driver reports it.
type fullError struct{}

func (fullError) Error() string { return "database or disk is full" }
func (fullError) Code() int     { return 13 }

// Classify driver errors by storage class.
func ExampleIsFull() {
	var err error = fullError{}
	fmt.Println(sqlitedb.IsFull(err), sqlitedb.IsIO(err), sqlitedb.IsCorrupt(err), sqlitedb.IsBusy(err))
	// Output: true false false false
}

// Run maintenance on a live database: check it, move the WAL into the
// database file, and read the file sizes for a metrics gauge.
func ExampleDB_Checkpoint() {
	dir := exampleDir()
	defer func() { _ = os.RemoveAll(dir) }()
	ctx := context.Background()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE t (v INTEGER)"); err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println("quick check:", db.QuickCheck(ctx))
	fmt.Println("pragmas:", db.VerifyPragmas(ctx))
	res, err := db.Checkpoint(ctx, sqlitedb.CheckpointTruncate)
	fmt.Println("checkpoint:", res.Busy, err)
	dbBytes, walBytes := db.Sizes()
	fmt.Println("sizes:", dbBytes > 0, walBytes)
	fmt.Println("writer queue:", db.WriterQueue())
	// Output:
	// quick check: <nil>
	// pragmas: <nil>
	// checkpoint: false <nil>
	// sizes: true 0
	// writer queue: 0
}
