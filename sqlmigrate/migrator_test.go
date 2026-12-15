package sqlmigrate_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlmigrate"
)

func TestUpFreshAndIdempotent(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 6_789_000, time.FixedZone("x", 3600))
	stored := at.Truncate(time.Millisecond) // applied_at keeps milliseconds
	m := mustNew(t, base(), sqlmigrate.WithNow(func() time.Time { return at }))

	res, err := m.Up(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if res.From != 0 || res.To != 3 || len(res.Applied) != 3 {
		t.Fatalf("result = %+v, want 0 -> 3 with 3 applied", res)
	}
	for i, r := range res.Applied {
		want := base()[i]
		if r.Version != want.Version || r.Name != want.Name || r.Checksum != sqlmigrate.Checksum(want.SQL) {
			t.Errorf("applied[%d] = %+v, want version %d name %q", i, r, want.Version, want.Name)
		}
		if !r.AppliedAt.Equal(stored) || r.AppliedAt.Location() != time.UTC {
			t.Errorf("applied[%d].AppliedAt = %v, want %v in UTC", i, r.AppliedAt, stored)
		}
	}
	for _, name := range []string{"users", "notes", sqlmigrate.DefaultTable} {
		if !tableExists(t, db, name) {
			t.Errorf("table %s missing", name)
		}
	}

	again, err := m.Up(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if again.From != 3 || again.To != 3 || len(again.Applied) != 0 {
		t.Fatalf("second Up = %+v, want nothing applied", again)
	}

	st, err := m.Status(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if st.Current != 3 || st.Latest != 3 || len(st.Applied) != 3 || len(st.Pending) != 0 || st.Err() != nil {
		t.Fatalf("status = %+v", st)
	}
	if got := st.Applied[0].AppliedAt; !got.Equal(stored) || got.Location() != time.UTC {
		t.Errorf("stored AppliedAt = %v, want %v UTC", got, stored)
	}
	if !st.Applied[0].AppliedAt.Equal(res.Applied[0].AppliedAt) {
		t.Errorf("Status AppliedAt %v differs from Result %v", st.Applied[0].AppliedAt, res.Applied[0].AppliedAt)
	}
	var raw int64
	if err := db.QueryRowContext(t.Context(), "SELECT applied_at FROM schema_migrations WHERE version = 1").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if want := stored.UnixMilli(); raw != want {
		t.Errorf("raw applied_at = %d, want %d (Unix milliseconds)", raw, want)
	}
}

func TestStatusReadOnly(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	st, err := mustNew(t, base()).Status(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if st.Current != 0 || len(st.Applied) != 0 || len(st.Pending) != 3 || st.Err() != nil {
		t.Fatalf("status = %+v, want 3 pending on an empty database", st)
	}
	if tableExists(t, db, sqlmigrate.DefaultTable) {
		t.Error("Status created the migrations table")
	}
}

func TestUpRefusesForeignShapedTable(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	// A table of the same name with another shape, as golang-migrate keeps.
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE schema_migrations (version BIGINT NOT NULL PRIMARY KEY, dirty BOOLEAN NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	res, err := mustNew(t, base()).Up(t.Context(), db)
	if err == nil {
		t.Fatal("Up on a foreign-shaped table succeeded")
	}
	if !strings.Contains(err.Error(), "WithTable") {
		t.Errorf("error %q does not point to WithTable", err)
	}
	if len(res.Applied) != 0 {
		t.Errorf("applied %d migrations, want none", len(res.Applied))
	}
}

func TestUpIncrementalAndBeforeApply(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	type call struct{ from, to int64 }
	var calls []call
	hook := sqlmigrate.WithBeforeApply(func(_ context.Context, from, to int64) error {
		calls = append(calls, call{from, to})
		return nil
	})

	mustUp(t, db, base()[:1], hook)
	res := mustUp(t, db, base(), hook)
	mustUp(t, db, base(), hook) // nothing pending: no call

	if res.From != 1 || res.To != 3 || len(res.Applied) != 2 {
		t.Fatalf("result = %+v", res)
	}
	want := []call{{0, 1}, {1, 3}}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Errorf("call %d = %v, want %v", i, calls[i], want[i])
		}
	}
}

func TestBeforeApplyError(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	stop := errors.New("no snapshot")
	m := mustNew(t, base(), sqlmigrate.WithBeforeApply(func(context.Context, int64, int64) error { return stop }))
	res, err := m.Up(t.Context(), db)
	if !errors.Is(err, stop) {
		t.Fatalf("err = %v, want %v", err, stop)
	}
	if len(res.Applied) != 0 || tableExists(t, db, "users") {
		t.Fatal("migrations ran despite the hook error")
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	edited := base()
	edited[1].SQL = "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL);"
	crlf := base()
	crlf[0].SQL = "CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);\r\n"
	base0 := base()
	base0[0].SQL += "\n"

	tests := []struct {
		name    string
		applied []sqlmigrate.Migration
		known   []sqlmigrate.Migration
		opts    []sqlmigrate.Option
		want    error
		check   func(t *testing.T, st sqlmigrate.Status)
	}{
		{
			name:    "too new",
			applied: base(),
			known:   base()[:2],
			want:    sqlmigrate.ErrTooNew,
			check: func(t *testing.T, st sqlmigrate.Status) {
				t.Helper()
				if len(st.TooNew) != 1 || st.TooNew[0].Version != 3 || st.Current != 3 || st.Latest != 2 {
					t.Errorf("status = %+v", st)
				}
			},
		},
		{
			name:    "unknown",
			applied: base(),
			known:   []sqlmigrate.Migration{base()[0], base()[2]},
			want:    sqlmigrate.ErrUnknown,
			check: func(t *testing.T, st sqlmigrate.Status) {
				t.Helper()
				if len(st.Unknown) != 1 || st.Unknown[0].Version != 2 {
					t.Errorf("unknown = %+v", st.Unknown)
				}
			},
		},
		{
			name:    "out of order",
			applied: []sqlmigrate.Migration{base()[0], base()[2]},
			known:   base(),
			want:    sqlmigrate.ErrOutOfOrder,
			check: func(t *testing.T, st sqlmigrate.Status) {
				t.Helper()
				if len(st.OutOfOrder) != 1 || st.OutOfOrder[0].Version != 2 || len(st.Pending) != 0 {
					t.Errorf("status = %+v", st)
				}
			},
		},
		{
			name:    "checksum",
			applied: base(),
			known:   edited,
			want:    sqlmigrate.ErrChecksum,
			check: func(t *testing.T, st sqlmigrate.Status) {
				t.Helper()
				if len(st.Changed) != 1 || st.Changed[0].Version != 2 {
					t.Errorf("changed = %+v", st.Changed)
				}
			},
		},
		{
			name:    "checksum off",
			applied: base(),
			known:   edited,
			opts:    []sqlmigrate.Option{sqlmigrate.WithChecksums(false)},
		},
		{
			name:    "crlf is not an edit",
			applied: base0,
			known:   crlf,
		},
		{
			name:    "sql replaced by func",
			applied: base(),
			known: append(base()[:1:1], sqlmigrate.Migration{
				Version: 2, Func: func(context.Context, *sql.Tx) error { return nil },
			}, base()[2]),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			mustUp(t, db, tt.applied)
			m := mustNew(t, tt.known, tt.opts...)
			st, err := m.Status(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			if !errors.Is(st.Err(), tt.want) || (tt.want == nil) != (st.Err() == nil) {
				t.Fatalf("Status.Err = %v, want %v", st.Err(), tt.want)
			}
			if tt.check != nil {
				tt.check(t, st)
			}
			res, err := m.Up(t.Context(), db)
			if !errors.Is(err, tt.want) || (tt.want == nil) != (err == nil) {
				t.Fatalf("Up err = %v, want %v", err, tt.want)
			}
			if len(res.Applied) != 0 || res.From != st.Current || res.To != st.Current {
				t.Errorf("Up result = %+v, want nothing applied", res)
			}
		})
	}
}

func TestEmptyStoredChecksumIsNotVerified(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	mustUp(t, db, base())
	if _, err := db.ExecContext(t.Context(), "UPDATE schema_migrations SET checksum = ''"); err != nil {
		t.Fatal(err)
	}
	edited := base()
	edited[0].SQL = "-- edited\n" + edited[0].SQL
	if _, err := mustNew(t, edited).Up(t.Context(), db); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationFailure(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	tests := []struct {
		name    string
		bad     sqlmigrate.Migration
		opts    []sqlmigrate.Option
		wantErr error
	}{
		{
			name: "sql error rolls back the whole migration",
			bad:  sqlmigrate.Migration{Version: 3, Name: "bad", SQL: "CREATE TABLE half (id INTEGER); SELECT * FROM missing_table;"},
		},
		{
			name: "func error",
			bad: sqlmigrate.Migration{Version: 3, Name: "bad", Func: func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, "CREATE TABLE half (id INTEGER)"); err != nil {
					return err
				}
				return boom
			}},
			wantErr: boom,
		},
		{
			name: "after each error",
			bad:  sqlmigrate.Migration{Version: 3, Name: "bad", SQL: "CREATE TABLE half (id INTEGER);"},
			opts: []sqlmigrate.Option{sqlmigrate.WithAfterEach(func(_ context.Context, _ *sql.Tx, m sqlmigrate.Migration) error {
				if m.Version == 3 {
					return boom
				}
				return nil
			})},
			wantErr: boom,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			migs := slices.Concat(base()[:2], []sqlmigrate.Migration{tt.bad, {Version: 4, SQL: "CREATE TABLE after (id INTEGER);"}})
			res, err := mustNew(t, migs, tt.opts...).Up(t.Context(), db)
			me, ok := errors.AsType[*sqlmigrate.MigrationError](err)
			if !ok {
				t.Fatalf("err = %v, want *MigrationError", err)
			}
			if me.Version != 3 || me.Name != "bad" || !strings.HasPrefix(me.Error(), "sqlmigrate: migration 3 (bad): ") {
				t.Errorf("error = %q (%+v)", me.Error(), me)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want it to wrap %v", err, tt.wantErr)
			}
			if res.From != 0 || res.To != 2 || len(res.Applied) != 2 {
				t.Errorf("result = %+v, want 0 -> 2", res)
			}
			if tableExists(t, db, "half") || tableExists(t, db, "after") {
				t.Error("failed migration was not rolled back, or a later one ran")
			}
			st, err := mustNew(t, migs).Status(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			if st.Current != 2 || len(st.Pending) != 2 {
				t.Errorf("status after failure = %+v", st)
			}
		})
	}
}

func TestAfterEachSeesEveryMigration(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	var seen []int64
	mustUp(t, db, base(), sqlmigrate.WithAfterEach(func(ctx context.Context, tx *sql.Tx, m sqlmigrate.Migration) error {
		seen = append(seen, m.Version)
		rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		if rows.Next() {
			return errors.New("foreign key violation")
		}
		return rows.Err()
	}))
	if len(seen) != 3 || seen[0] != 1 || seen[2] != 3 {
		t.Fatalf("seen = %v", seen)
	}
}

func TestFuncMigration(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	migs := append(base(), sqlmigrate.Migration{Version: 4, Name: "seed", Func: func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO users (email) VALUES ('a@example.com')")
		return err
	}})
	res := mustUp(t, db, migs)
	if res.Applied[3].Checksum != "" {
		t.Errorf("func checksum = %q, want empty", res.Applied[3].Checksum)
	}
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM users").Scan(&n); err != nil || n != 1 {
		t.Fatalf("users = %d, %v", n, err)
	}
}

func TestOptions(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	tick := time.Unix(0, 0)
	now := func() time.Time { tick = tick.Add(time.Second); return tick }
	res := mustUp(t, db, base()[:1],
		sqlmigrate.WithTable("main.app_migrations"),
		sqlmigrate.WithPlaceholder(nil), // the default "?"
		sqlmigrate.WithLogger(logger),
		sqlmigrate.WithNow(now),
	)
	if len(res.Applied) != 1 || !tableExists(t, db, "app_migrations") || tableExists(t, db, sqlmigrate.DefaultTable) {
		t.Fatalf("custom table not used: %+v", res)
	}
	want := `{"level":"INFO","msg":"sqlmigrate: migration applied","version":1,"name":"create_users","duration":2000000000}`
	if got := strings.TrimSpace(logs.String()); got != want {
		t.Errorf("log = %s, want %s", got, want)
	}

	dollarish := mustUp(t, db, base(), sqlmigrate.WithTable("main.app_migrations"),
		sqlmigrate.WithPlaceholder(func(n int) string { return "?" + strconv.Itoa(n) }))
	if len(dollarish.Applied) != 2 {
		t.Fatalf("numbered placeholders: %+v", dollarish)
	}
}

func TestNewInvalid(t *testing.T) {
	t.Parallel()
	noop := func(context.Context, *sql.Tx) error { return nil }
	tests := []struct {
		name  string
		migs  []sqlmigrate.Migration
		table string
	}{
		{name: "zero version", migs: []sqlmigrate.Migration{{SQL: "SELECT 1"}}},
		{name: "negative version", migs: []sqlmigrate.Migration{{Version: -1, SQL: "SELECT 1"}}},
		{name: "duplicate", migs: []sqlmigrate.Migration{{Version: 2, Name: "a", SQL: "SELECT 1"}, {Version: 2, Name: "b", SQL: "SELECT 2"}}},
		{name: "both", migs: []sqlmigrate.Migration{{Version: 1, SQL: "SELECT 1", Func: noop}}},
		{name: "neither", migs: []sqlmigrate.Migration{{Version: 1, Name: "x"}}},
		{name: "blank sql", migs: []sqlmigrate.Migration{{Version: 1, SQL: " \n\t"}}},
		{name: "empty table", table: ""},
		{name: "quoted table", table: `"migrations"`},
		{name: "table with space", table: "schema migrations"},
		{name: "table starts with digit", table: "1migrations"},
		{name: "three part table", table: "a.b.c"},
		{name: "empty schema", table: ".migrations"},
		{name: "empty table part", table: "main."},
		{name: "injection", table: "t; DROP TABLE users"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var opts []sqlmigrate.Option
			if tt.migs == nil {
				opts = append(opts, sqlmigrate.WithTable(tt.table))
			}
			_, err := sqlmigrate.New(tt.migs, opts...)
			if !errors.Is(err, sqlmigrate.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestNewSortsAndCopies(t *testing.T) {
	t.Parallel()
	migs := []sqlmigrate.Migration{base()[2], base()[0], base()[1]}
	m := mustNew(t, migs)
	migs[0].SQL = "DROP TABLE users"
	if m.Latest() != 3 {
		t.Fatalf("Latest = %d", m.Latest())
	}
	db := openDB(t)
	res := mustUp(t, db, migs[1:]) // versions 1, 2 from the caller's slice
	if res.To != 2 {
		t.Fatalf("res = %+v", res)
	}
	if _, err := m.Up(t.Context(), db); err != nil {
		t.Fatalf("Migrator used the caller's edited slice: %v", err)
	}
	if mustNew(t, nil).Latest() != 0 {
		t.Fatal("empty Latest != 0")
	}
}

func TestEmptySetOnlyChecks(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	res, err := mustNew(t, nil).Up(t.Context(), db)
	if err != nil || res.From != 0 || res.To != 0 || len(res.Applied) != 0 {
		t.Fatalf("Up = %+v, %v", res, err)
	}
	mustUp(t, db, base()[:1])
	if _, err := mustNew(t, nil).Up(t.Context(), db); !errors.Is(err, sqlmigrate.ErrTooNew) {
		t.Fatalf("err = %v, want ErrTooNew", err)
	}
}

func TestDatabaseErrors(t *testing.T) {
	t.Parallel()
	t.Run("closed", func(t *testing.T) {
		t.Parallel()
		db := openDB(t)
		_ = db.Close()
		if _, err := mustNew(t, base()).Up(t.Context(), db); err == nil || !strings.Contains(err.Error(), "create migrations table") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("query", func(t *testing.T) {
		t.Parallel()
		db := &faultDB{DB: openDB(t), failQuery: true}
		if _, err := mustNew(t, base()).Status(t.Context(), db); !errors.Is(err, errFault) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("begin", func(t *testing.T) {
		t.Parallel()
		db := &faultDB{DB: openDB(t), failBegin: true}
		_, err := mustNew(t, base()).Up(t.Context(), db)
		me, ok := errors.AsType[*sqlmigrate.MigrationError](err)
		if !ok || me.Version != 1 || !errors.Is(err, errFault) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("bad table contents", func(t *testing.T) {
		t.Parallel()
		db := openDB(t)
		if _, err := db.ExecContext(t.Context(), "CREATE TABLE schema_migrations (version INTEGER NOT NULL PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at INTEGER NOT NULL)"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "INSERT INTO schema_migrations VALUES (1, 'x', '', 'yesterday')"); err != nil {
			t.Fatal(err)
		}
		if _, err := mustNew(t, base()).Status(t.Context(), db); err == nil || !strings.Contains(err.Error(), "read migrations table") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("record conflict", func(t *testing.T) {
		t.Parallel()
		db := openDB(t)
		// Another tool recorded version 1 under a table the migration itself creates.
		migs := []sqlmigrate.Migration{{Version: 1, SQL: "INSERT INTO schema_migrations VALUES (1, 'other', '', 0);"}}
		_, err := mustNew(t, migs).Up(t.Context(), db)
		if me, ok := errors.AsType[*sqlmigrate.MigrationError](err); !ok || !strings.Contains(me.Error(), "record version") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestContextCanceled(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	m := mustNew(t, base(), sqlmigrate.WithBeforeApply(func(context.Context, int64, int64) error {
		cancel()
		return nil
	}))
	res, err := m.Up(ctx, db)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(res.Applied) != 0 {
		t.Fatalf("applied %+v after cancel", res.Applied)
	}
}

func TestConn(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if res := mustUp(t, conn, base()); res.To != 3 {
		t.Fatalf("res = %+v", res)
	}
}

func TestConcurrentStatus(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	m := mustNew(t, base())
	if _, err := m.Up(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			st, err := m.Status(t.Context(), db)
			if err != nil || st.Current != 3 || m.Latest() != 3 {
				t.Errorf("status = %+v, %v", st, err)
			}
		})
	}
	wg.Wait()
}

func TestFuncPanicReleasesConnection(t *testing.T) {
	t.Parallel()
	db := openDB(t) // one connection: a leaked tx would wedge it
	migs := append(base(), sqlmigrate.Migration{Version: 4, Name: "boom", Func: func(context.Context, *sql.Tx) error {
		panic("kaboom")
	}})
	_, err := mustNew(t, migs).Up(t.Context(), db)
	var me *sqlmigrate.MigrationError
	if !errors.As(err, &me) || me.Version != 4 || !strings.Contains(err.Error(), "kaboom") {
		t.Fatalf("err = %v, want MigrationError for version 4 mentioning the panic", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("connection not released: %v", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT 1"); err != nil {
		t.Fatalf("connection not usable: %v", err)
	}
}

func TestFuncCommitReportsClearError(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	migs := append(base(), sqlmigrate.Migration{Version: 4, Name: "commits", Func: func(_ context.Context, tx *sql.Tx) error {
		return tx.Commit()
	}})
	_, err := mustNew(t, migs).Up(t.Context(), db)
	if err == nil || !strings.Contains(err.Error(), "committed or rolled back its transaction") {
		t.Fatalf("err = %v", err)
	}
}
