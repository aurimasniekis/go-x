package sqlmigrate_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/sqlmigrate"
)

func TestLoadNoTransaction(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		text string
		want bool
	}{
		{"goose before up", "-- +goose NO TRANSACTION\n-- +goose Up\nSELECT 1;\n", true},
		{"goose lower case", "-- +goose no transaction\n-- +goose Up\nSELECT 1;\n", true},
		{"goose after down", "-- +goose Up\nSELECT 1;\n-- +goose Down\n-- +goose NO TRANSACTION\nSELECT 2;\n", true},
		{"native", "-- +sqlmigrate NO TRANSACTION\nSELECT 1;\n", true},
		{"none", "SELECT 1;\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			migs, err := sqlmigrate.Load(fstest.MapFS{"1_a.sql": {Data: []byte(tt.text)}})
			if err != nil {
				t.Fatal(err)
			}
			if migs[0].NoTransaction != tt.want {
				t.Fatalf("NoTransaction = %v, want %v", migs[0].NoTransaction, tt.want)
			}
		})
	}
}

func TestNewRejectsNoTransactionFunc(t *testing.T) {
	t.Parallel()
	_, err := sqlmigrate.New([]sqlmigrate.Migration{{
		Version: 1, NoTransaction: true,
		Func: func(ctx context.Context, tx *sql.Tx) error { return nil },
	}})
	if !errors.Is(err, sqlmigrate.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestUpNoTransaction(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	// VACUUM cannot run inside a transaction.
	migs := []sqlmigrate.Migration{
		{Version: 1, Name: "create", SQL: "CREATE TABLE t (id INTEGER PRIMARY KEY);"},
		{Version: 2, Name: "vacuum", SQL: "VACUUM;", NoTransaction: true},
	}
	afterEach := 0
	opts := []sqlmigrate.Option{sqlmigrate.WithAfterEach(func(context.Context, *sql.Tx, sqlmigrate.Migration) error {
		afterEach++
		return nil
	})}
	res := mustUp(t, db, migs, opts...)
	if len(res.Applied) != 2 || res.To != 2 {
		t.Fatalf("result = %+v", res)
	}
	if afterEach != 1 {
		t.Fatalf("afterEach calls = %d, want 1 (not for the no-transaction migration)", afterEach)
	}
	res = mustUp(t, db, migs, opts...)
	if len(res.Applied) != 0 {
		t.Fatalf("second Up applied %d", len(res.Applied))
	}
	st, err := mustNew(t, migs).Status(t.Context(), db)
	if err != nil || st.Current != 2 || st.Err() != nil || st.Applied[1].Checksum != sqlmigrate.Checksum("VACUUM;") {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestUpNoTransactionFailureRecordsNothing(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	migs := []sqlmigrate.Migration{
		// The first statement succeeds and stays; the second fails.
		{Version: 1, SQL: "CREATE TABLE t (id INTEGER); INSERT INTO missing VALUES (1);", NoTransaction: true},
	}
	_, err := mustNew(t, migs).Up(t.Context(), db)
	if _, ok := errors.AsType[*sqlmigrate.MigrationError](err); !ok {
		t.Fatalf("err = %v, want MigrationError", err)
	}
	if !tableExists(t, db, "t") {
		t.Fatal("partial effect should remain")
	}
	st, err := mustNew(t, migs).Status(t.Context(), db)
	if err != nil || st.Current != 0 {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestUpNoTransactionRecordFailure(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	// Dropping the migrations table inside the migration makes recording fail.
	migs := []sqlmigrate.Migration{{Version: 1, SQL: "DROP TABLE schema_migrations;", NoTransaction: true}}
	_, err := mustNew(t, migs).Up(t.Context(), db)
	if _, ok := errors.AsType[*sqlmigrate.MigrationError](err); !ok {
		t.Fatalf("err = %v, want MigrationError", err)
	}
}

func TestImportGoose(t *testing.T) {
	t.Parallel()
	migs := []sqlmigrate.Migration{
		{Version: 1, Name: "one", SQL: "CREATE TABLE a (id INTEGER);"},
		{Version: 2, Name: "two", SQL: "CREATE TABLE b (id INTEGER);"},
		{Version: 3, Name: "three", SQL: "CREATE TABLE c (id INTEGER);"},
	}
	db := openDB(t)
	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL, tstamp TIMESTAMP DEFAULT CURRENT_TIMESTAMP)")
	// 0 is goose's bookkeeping row; 3 was applied and rolled back.
	exec("INSERT INTO goose_db_version (version_id, is_applied) VALUES (0,1),(1,1),(2,1),(3,1),(3,0)")
	// The tables goose already made.
	exec("CREATE TABLE a (id INTEGER); CREATE TABLE b (id INTEGER);")

	m := mustNew(t, migs)
	n, err := m.ImportGoose(t.Context(), db, "")
	if err != nil || n != 2 {
		t.Fatalf("ImportGoose = %d, %v; want 2", n, err)
	}
	n, err = m.ImportGoose(t.Context(), db, "goose_db_version")
	if err != nil || n != 0 {
		t.Fatalf("second ImportGoose = %d, %v; want 0", n, err)
	}
	st, err := m.Status(t.Context(), db)
	if err != nil || st.Current != 2 || len(st.Pending) != 1 || st.Err() != nil || st.Applied[0].Name != "one" {
		t.Fatalf("status = %+v, %v", st, err)
	}
	// Up runs only version 3; versions 1 and 2 would fail as the tables exist.
	res, err := m.Up(t.Context(), db)
	if err != nil || len(res.Applied) != 1 || res.Applied[0].Version != 3 {
		t.Fatalf("Up = %+v, %v", res, err)
	}
}

func TestImportGooseErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		table string
		want  error
	}{
		{"bad name", "x; DROP TABLE y", sqlmigrate.ErrInvalid},
		{"missing table", "nope", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			n, err := mustNew(t, nil).ImportGoose(t.Context(), db, tt.table)
			if err == nil || n != 0 || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("ImportGoose = %d, %v", n, err)
			}
		})
	}
	t.Run("faulty db", func(t *testing.T) {
		t.Parallel()
		db := openDB(t)
		if _, err := db.ExecContext(t.Context(), "CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY, version_id INTEGER, is_applied INTEGER); INSERT INTO goose_db_version (version_id, is_applied) VALUES (1,1)"); err != nil {
			t.Fatal(err)
		}
		m := mustNew(t, nil)
		if _, err := m.ImportGoose(t.Context(), &faultDB{DB: db, failBegin: true}, ""); !errors.Is(err, errFault) {
			t.Fatalf("begin: %v", err)
		}
		if _, err := m.ImportGoose(t.Context(), &faultDB{DB: db, failQuery: true}, ""); !errors.Is(err, errFault) {
			t.Fatalf("query: %v", err)
		}
	})
}

func TestWithSnapshots(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "backups")
	db := openDB(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time { now = now.Add(time.Second); return now }
	take := func(_ context.Context, dst string) error { return os.WriteFile(dst, []byte("x"), 0o600) }
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep-me.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var migs []sqlmigrate.Migration
	for v := 1; v <= 5; v++ {
		migs = append(migs, sqlmigrate.Migration{Version: int64(v), SQL: fmt.Sprintf("CREATE TABLE t%d (id INTEGER);", v)})
		hooked := 0
		mustUp(t, db, migs, sqlmigrate.WithClock(clock), sqlmigrate.WithSnapshots(dir, 3, take),
			sqlmigrate.WithBeforeApply(func(context.Context, int64, int64) error { hooked++; return nil }))
		if hooked != 1 {
			t.Fatalf("hook calls = %d", hooked)
		}
	}
	// Nothing pending: no snapshot.
	mustUp(t, db, migs, sqlmigrate.WithClock(clock), sqlmigrate.WithSnapshots(dir, 3, take))
	entries, _ := os.ReadDir(dir)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if len(got) != 4 || got[0] != "keep-me.txt" {
		t.Fatalf("files = %v, want the note and 3 snapshots", got)
	}
	for i, suffix := range []string{"-v2-to-v3.db", "-v3-to-v4.db", "-v4-to-v5.db"} {
		if !strings.HasPrefix(got[i+1], "pre-migrate-2026") || !strings.HasSuffix(got[i+1], suffix) {
			t.Fatalf("files = %v, want the newest three", got)
		}
	}
}

func TestWithSnapshotsErrors(t *testing.T) {
	t.Parallel()
	take := func(context.Context, string) error { return nil }
	for name, opt := range map[string]sqlmigrate.Option{
		"empty dir": sqlmigrate.WithSnapshots("", 1, take),
		"keep zero": sqlmigrate.WithSnapshots(t.TempDir(), 0, take),
		"nil take":  sqlmigrate.WithSnapshots(t.TempDir(), 1, nil),
	} {
		if _, err := sqlmigrate.New(nil, opt); !errors.Is(err, sqlmigrate.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	migs := base()
	t.Run("take fails", func(t *testing.T) {
		t.Parallel()
		db := openDB(t)
		_, err := mustNew(t, migs, sqlmigrate.WithSnapshots(t.TempDir(), 1,
			func(context.Context, string) error { return errFault })).Up(t.Context(), db)
		if !errors.Is(err, errFault) || tableExists(t, db, "users") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("dir is a file", func(t *testing.T) {
		t.Parallel()
		f := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := mustNew(t, migs, sqlmigrate.WithSnapshots(filepath.Join(f, "sub"), 1, take)).Up(t.Context(), openDB(t))
		if err == nil {
			t.Fatal("want error")
		}
	})
}
