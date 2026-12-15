package sqlmigrate_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing/fstest"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/sqlmigrate"
)

// memoryDB opens an in-memory SQLite database on a single connection (each
// connection of ":memory:" would be its own database).
func memoryDB() *sql.DB {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		panic(err) // the driver is registered and the name is fixed: cannot happen
	}
	db.SetMaxOpenConns(1)
	return db
}

// Load numbered SQL files, then apply them. In a program the files are
// embedded: //go:embed migrations/*.sql, then fs.Sub(files, "migrations").
func Example() {
	files := fstest.MapFS{
		"0001_create_users.sql": {Data: []byte("CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);")},
		"0002_create_notes.sql": {Data: []byte("CREATE TABLE notes (id INTEGER PRIMARY KEY, user_id INTEGER, body TEXT);")},
	}
	db := memoryDB()
	defer func() { _ = db.Close() }()

	migs, err := sqlmigrate.Load(files)
	if err != nil {
		fmt.Println(err)
		return
	}
	m, err := sqlmigrate.New(migs)
	if err != nil {
		fmt.Println(err)
		return
	}
	res, err := m.Up(context.Background(), db)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, r := range res.Applied {
		fmt.Println("applied", r.Version, r.Name)
	}
	fmt.Printf("version %d -> %d\n", res.From, res.To)

	// Running again applies nothing.
	res, _ = m.Up(context.Background(), db)
	fmt.Println("applied on second run:", len(res.Applied))
	// Output:
	// applied 1 create_users
	// applied 2 create_notes
	// version 0 -> 2
	// applied on second run: 0
}

// Mix SQL with a Go migration for data changes that are awkward in SQL. The
// function runs inside the migration's transaction.
func ExampleMigration_func() {
	db := memoryDB()
	defer func() { _ = db.Close() }()

	m, err := sqlmigrate.New([]sqlmigrate.Migration{
		{Version: 1, Name: "create_users", SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);"},
		{Version: 2, Name: "lowercase_emails", Func: func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "UPDATE users SET email = lower(email)")
			return err
		}},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	res, err := m.Up(context.Background(), db)
	fmt.Println(res.To, err)
	// Output: 2 <nil>
}

// Status shows where a database stands without migrating it.
func ExampleMigrator_Status() {
	db := memoryDB()
	defer func() { _ = db.Close() }()
	migs := []sqlmigrate.Migration{
		{Version: 1, Name: "create_users", SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY);"},
		{Version: 2, Name: "create_notes", SQL: "CREATE TABLE notes (id INTEGER PRIMARY KEY);"},
	}
	first, _ := sqlmigrate.New(migs[:1])
	_, _ = first.Up(context.Background(), db)

	m, _ := sqlmigrate.New(migs)
	st, err := m.Status(context.Background(), db)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("current %d, latest %d, pending %d, problem: %v\n", st.Current, st.Latest, len(st.Pending), st.Err())
	// Output: current 1, latest 2, pending 1, problem: <nil>
}

// An older binary refuses a database that a newer release migrated, instead
// of running against a schema it does not know.
func ExampleErrTooNew() {
	db := memoryDB()
	defer func() { _ = db.Close() }()
	newer, _ := sqlmigrate.New([]sqlmigrate.Migration{
		{Version: 1, SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY);"},
		{Version: 2, Name: "create_notes", SQL: "CREATE TABLE notes (id INTEGER PRIMARY KEY);"},
	})
	_, _ = newer.Up(context.Background(), db)

	older, _ := sqlmigrate.New([]sqlmigrate.Migration{
		{Version: 1, SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY);"},
	})
	_, err := older.Up(context.Background(), db)
	fmt.Println(errors.Is(err, sqlmigrate.ErrTooNew))
	fmt.Println(err)
	// Output:
	// true
	// sqlmigrate: database schema is newer than the known migrations: applied 2 (create_notes), latest known 1; run a newer release or restore a backup
}

// A failed migration is rolled back; the ones before it stay applied.
func ExampleMigrationError() {
	db := memoryDB()
	defer func() { _ = db.Close() }()
	m, _ := sqlmigrate.New([]sqlmigrate.Migration{
		{Version: 1, Name: "create_users", SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY);"},
		{Version: 2, Name: "broken", SQL: "ALTER TABLE missing ADD COLUMN x TEXT;"},
	})
	res, err := m.Up(context.Background(), db)
	if me, ok := errors.AsType[*sqlmigrate.MigrationError](err); ok {
		fmt.Println("failed:", me.Version, me.Name)
	}
	fmt.Println("now at:", res.To)
	// Output:
	// failed: 2 broken
	// now at: 1
}

// Take a backup before a database that already has data is migrated. The
// hook runs once, only when there is something to apply.
func ExampleWithBeforeApply() {
	db := memoryDB()
	defer func() { _ = db.Close() }()
	snapshot := func(ctx context.Context, from, to int64) error {
		if from == 0 {
			return nil // a new database has nothing to save
		}
		fmt.Printf("snapshot before %d -> %d\n", from, to)
		return nil // for SQLite: VACUUM INTO a backup file here
	}
	migs := []sqlmigrate.Migration{
		{Version: 1, SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY);"},
		{Version: 2, SQL: "CREATE TABLE notes (id INTEGER PRIMARY KEY);"},
	}
	for _, n := range []int{1, 2, 2} {
		m, _ := sqlmigrate.New(migs[:n], sqlmigrate.WithBeforeApply(snapshot))
		_, _ = m.Up(context.Background(), db)
	}
	// Output: snapshot before 1 -> 2
}

// Goose-style files can be loaded as they are: only the Up section runs.
func ExampleLoad() {
	files := fstest.MapFS{
		"00001_create_users.sql": {Data: []byte("-- +goose Up\nCREATE TABLE users (id INTEGER PRIMARY KEY);\n\n-- +goose Down\nDROP TABLE users;\n")},
	}
	migs, err := sqlmigrate.Load(files)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("%d %s %q\n", migs[0].Version, migs[0].Name, migs[0].SQL)
	// Output: 1 create_users "CREATE TABLE users (id INTEGER PRIMARY KEY);\n\n"
}

// A migration that cannot run in a transaction, such as VACUUM, is marked
// with a goose or sqlmigrate annotation. It is not atomic, so keep it safe
// to repeat.
func ExampleMigration_noTransaction() {
	files := fstest.MapFS{
		"0001_create_users.sql": {Data: []byte("CREATE TABLE users (id INTEGER PRIMARY KEY);")},
		"0002_compact.sql":      {Data: []byte("-- +sqlmigrate NO TRANSACTION\nVACUUM;\n")},
	}
	migs, err := sqlmigrate.Load(files)
	if err != nil {
		fmt.Println(err)
		return
	}
	db := memoryDB()
	defer func() { _ = db.Close() }()
	m, _ := sqlmigrate.New(migs)
	res, err := m.Up(context.Background(), db)
	fmt.Println(migs[1].NoTransaction, res.To, err)
	// Output: true 2 <nil>
}

// Adopt a database that goose migrated: the applied versions are recorded
// once and Up applies only what goose had not.
func ExampleMigrator_ImportGoose() {
	db := memoryDB()
	defer func() { _ = db.Close() }()
	for _, q := range []string{
		"CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL)",
		"INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1), (1, 1)",
		"CREATE TABLE users (id INTEGER PRIMARY KEY)",
	} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			fmt.Println(err)
			return
		}
	}
	m, _ := sqlmigrate.New([]sqlmigrate.Migration{
		{Version: 1, Name: "create_users", SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY);"},
		{Version: 2, Name: "create_notes", SQL: "CREATE TABLE notes (id INTEGER PRIMARY KEY);"},
	})
	imported, err := m.ImportGoose(context.Background(), db, "")
	fmt.Println("imported:", imported, err)
	res, err := m.Up(context.Background(), db)
	fmt.Println("applied:", len(res.Applied), err)
	// Output:
	// imported: 1 <nil>
	// applied: 1 <nil>
}

// Keep the last two pre-migration snapshots. take writes the copy; for
// SQLite pass the Snapshot method of the database handle.
func ExampleWithSnapshots() {
	dir, _ := os.MkdirTemp("", "snapshots")
	defer func() { _ = os.RemoveAll(dir) }()
	take := func(_ context.Context, dst string) error { return os.WriteFile(dst, []byte("copy"), 0o600) }
	db := memoryDB()
	defer func() { _ = db.Close() }()
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	migs := []sqlmigrate.Migration{
		{Version: 1, SQL: "CREATE TABLE a (id INTEGER);"},
		{Version: 2, SQL: "CREATE TABLE b (id INTEGER);"},
		{Version: 3, SQL: "CREATE TABLE c (id INTEGER);"},
	}
	for n := 1; n <= 3; n++ {
		m, _ := sqlmigrate.New(migs[:n], sqlmigrate.WithSnapshots(dir, 2, take),
			sqlmigrate.WithClock(func() time.Time { clock = clock.Add(time.Minute); return clock }))
		_, _ = m.Up(context.Background(), db)
	}
	entries, _ := os.ReadDir(dir)
	fmt.Println(len(entries), "snapshots kept")
	// Output: 2 snapshots kept
}

// Adopt a table of applied migrations that another runner (or this module's
// earlier release) wrote, whatever its time unit: versions, names and times
// are recorded in the new format, with checksums recomputed.
func ExampleMigrator_ImportLegacy() {
	db := memoryDB()
	defer func() { _ = db.Close() }()
	for _, q := range []string{
		"CREATE TABLE old_migrations (version INTEGER PRIMARY KEY, name TEXT, applied_at INTEGER)",
		"INSERT INTO old_migrations VALUES (1, 'create_users', 1767312000123456)", // microseconds
		"CREATE TABLE users (id INTEGER PRIMARY KEY)",
	} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			fmt.Println(err)
			return
		}
	}
	m, _ := sqlmigrate.New([]sqlmigrate.Migration{
		{Version: 1, Name: "create_users", SQL: "CREATE TABLE users (id INTEGER PRIMARY KEY);"},
		{Version: 2, Name: "create_notes", SQL: "CREATE TABLE notes (id INTEGER PRIMARY KEY);"},
	})
	n, err := m.ImportLegacy(context.Background(), db, "old_migrations")
	fmt.Println("imported:", n, err)
	st, _ := m.Status(context.Background(), db)
	fmt.Println(st.Applied[0].AppliedAt.Format(time.RFC3339Nano))
	res, err := m.Up(context.Background(), db)
	fmt.Println("applied:", len(res.Applied), err)
	// Output:
	// imported: 1 <nil>
	// 2026-01-02T00:00:00.123Z
	// applied: 1 <nil>
}

// Verify checks a migrations table that an app created from the Schema
// constant in its own bootstrap SQL.
func ExampleMigrator_Verify() {
	db := memoryDB()
	defer func() { _ = db.Close() }()
	m, _ := sqlmigrate.New(nil)
	_, _ = db.ExecContext(context.Background(), sqlmigrate.Schema)
	fmt.Println("matching table:", m.Verify(context.Background(), db))

	other := memoryDB()
	defer func() { _ = other.Close() }()
	_, _ = other.ExecContext(context.Background(), "CREATE TABLE schema_migrations (version BIGINT, dirty BOOLEAN)")
	err := m.Verify(context.Background(), other)
	fmt.Println("other columns:", errors.Is(err, sqlmigrate.ErrSchema))
	// Output:
	// matching table: <nil>
	// other columns: true
}
