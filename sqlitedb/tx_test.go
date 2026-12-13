package sqlitedb_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestTxCommitAndRollback(t *testing.T) {
	t.Parallel()
	errBoom := errors.New("boom")
	tests := []struct {
		name      string
		fn        func(ctx context.Context, tx *sqlitedb.Tx) error
		wantErr   error
		wantRows  int
		wantHooks []string
	}{
		{
			name: "commit",
			fn: func(ctx context.Context, tx *sqlitedb.Tx) error {
				tx.AfterCommit(nil) // ignored
				return put(ctx, tx, "a", 1)
			},
			wantRows: 1, wantHooks: []string{"first", "second"},
		},
		{
			name: "error rolls back",
			fn: func(ctx context.Context, tx *sqlitedb.Tx) error {
				if err := put(ctx, tx, "a", 1); err != nil {
					return err
				}
				return errBoom
			},
			wantErr: errBoom,
		},
		{
			name: "constraint",
			fn: func(ctx context.Context, tx *sqlitedb.Tx) error {
				if err := put(ctx, tx, "a", 1); err != nil {
					return err
				}
				return put(ctx, tx, "a", 2)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			ctx := t.Context()
			var hooks []string
			err := db.Tx(ctx, tt.name, func(tx *sqlitedb.Tx) error {
				tx.AfterCommit(func() { hooks = append(hooks, "first") })
				tx.AfterCommit(func() { hooks = append(hooks, "second") })
				return tt.fn(ctx, tx)
			})
			switch {
			case tt.name == "constraint":
				if !sqlitedb.IsConstraint(err) {
					t.Fatalf("Tx error = %v, want a constraint error", err)
				}
			case err != tt.wantErr: //nolint:errorlint // the function's error must come back unchanged
				t.Fatalf("Tx error = %v, want %v", err, tt.wantErr)
			}
			if got := count(t.Context(), t, db.Read()); got != tt.wantRows {
				t.Errorf("rows = %d, want %d", got, tt.wantRows)
			}
			if !slices.Equal(hooks, tt.wantHooks) {
				t.Errorf("hooks = %v, want %v", hooks, tt.wantHooks)
			}
		})
	}
}

func TestTxPanicRollsBack(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	func() {
		defer func() {
			if p := recover(); p != "kaboom" {
				t.Errorf("recovered %v, want kaboom", p)
			}
		}()
		_ = db.Tx(ctx, "panics", func(tx *sqlitedb.Tx) error {
			if err := put(ctx, tx, "a", 1); err != nil {
				return err
			}
			panic("kaboom")
		})
	}()
	if got := count(t.Context(), t, db.Read()); got != 0 {
		t.Errorf("rows after panic = %d, want 0", got)
	}
	// The writer is usable again: the connection is not stuck in a transaction.
	if err := db.Tx(ctx, "after", func(tx *sqlitedb.Tx) error { return put(ctx, tx, "b", 2) }); err != nil {
		t.Fatalf("Tx after panic: %v", err)
	}
}

func TestTxNilFuncPanics(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	for _, run := range []func(context.Context, string, func(*sqlitedb.Tx) error) error{db.Tx, db.ReadTx} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic for a nil function")
				}
			}()
			_ = run(t.Context(), "nil", nil)
		}()
	}
}

func TestTxContextDoneBeforeCommit(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	errStop := errors.New("stop")
	err := db.Tx(ctx, "canceled", func(tx *sqlitedb.Tx) error {
		if err := put(ctx, tx, "a", 1); err != nil {
			return err
		}
		cancel(errStop)
		return nil
	})
	if !errors.Is(err, errStop) {
		t.Fatalf("Tx error = %v, want the cancel cause", err)
	}
	if got := count(t.Context(), t, db.Read()); got != 0 {
		t.Errorf("rows = %d, want 0", got)
	}
}

func TestTxNow(t *testing.T) {
	t.Parallel()
	loc := time.FixedZone("UTC+3", 3*3600)
	fixed := time.Date(2026, 5, 4, 3, 2, 1, 987654321, loc)
	db := openDB(t, sqlitedb.WithNow(func() time.Time { return fixed }), sqlitedb.WithNow(nil))
	ctx := t.Context()
	err := db.Tx(ctx, "stamp", func(tx *sqlitedb.Tx) error {
		want := time.Date(2026, 5, 4, 0, 2, 1, 987000000, time.UTC)
		if !tx.Now().Equal(want) || tx.Now().Location() != time.UTC {
			t.Errorf("Now = %v, want %v", tx.Now(), want)
		}
		if got, want := tx.NowMillis(), want.UnixMilli(); got != want {
			t.Errorf("NowMillis = %d, want %d", got, want)
		}
		if tx.Name() != "stamp" || tx.ReadOnly() {
			t.Errorf("Name, ReadOnly = %q, %v", tx.Name(), tx.ReadOnly())
		}
		return put(ctx, tx, "at", int(tx.NowMillis()))
	})
	if err != nil {
		t.Fatal(err)
	}
	var ms int64
	if err := db.Read().QueryRowContext(ctx, "SELECT v FROM kv WHERE k = 'at'").Scan(&ms); err != nil {
		t.Fatal(err)
	}
	if got := sqlitedb.FromMillis(ms); !got.Equal(fixed.Truncate(time.Millisecond)) {
		t.Errorf("stored time = %v, want %v", got, fixed)
	}
}

func TestTxQueryMethods(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	err := db.Tx(ctx, "methods", func(tx *sqlitedb.Tx) error {
		st, err := tx.PrepareContext(ctx, "INSERT INTO kv (k, v) VALUES (?, ?)")
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for i := range 3 {
			if _, err := st.ExecContext(ctx, fmt.Sprint("k", i), i); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, "SELECT v FROM kv ORDER BY v")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		var got []int
		for rows.Next() {
			var v int
			if err := rows.Scan(&v); err != nil {
				return err
			}
			got = append(got, v)
		}
		if !slices.Equal(got, []int{0, 1, 2}) {
			t.Errorf("rows = %v", got)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReadTxSnapshot(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	if err := db.Tx(ctx, "seed", func(tx *sqlitedb.Tx) error { return put(ctx, tx, "a", 1) }); err != nil {
		t.Fatal(err)
	}
	var hooked bool
	err := db.ReadTx(ctx, "report", func(tx *sqlitedb.Tx) error {
		if !tx.ReadOnly() {
			t.Error("ReadOnly = false in ReadTx")
		}
		before := count(ctx, t, tx)
		// A write committed while the read transaction is open stays invisible to it.
		if err := db.Tx(ctx, "concurrent", func(w *sqlitedb.Tx) error { return put(ctx, w, "b", 2) }); err != nil {
			return err
		}
		if after := count(ctx, t, tx); after != before {
			t.Errorf("count changed inside ReadTx: %d -> %d", before, after)
		}
		if err := put(ctx, tx, "c", 3); err == nil {
			t.Error("write inside ReadTx succeeded")
		}
		tx.AfterCommit(func() { hooked = true })
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !hooked {
		t.Error("AfterCommit hook of a successful ReadTx did not run")
	}
	if got := count(t.Context(), t, db.Read()); got != 2 {
		t.Errorf("rows = %d, want 2", got)
	}
}

func TestTxObserver(t *testing.T) {
	t.Parallel()
	var (
		mu    sync.Mutex
		infos []sqlitedb.TxInfo
	)
	record := func(i sqlitedb.TxInfo) {
		mu.Lock()
		defer mu.Unlock()
		infos = append(infos, i)
	}
	var order []string
	db := openDB(t,
		sqlitedb.WithObserver(record),
		sqlitedb.WithObserver(nil),
		sqlitedb.WithObserver(func(sqlitedb.TxInfo) { order = append(order, "observer") }),
	)
	ctx := t.Context()
	errNope := errors.New("nope")
	_ = db.Tx(ctx, "ok", func(tx *sqlitedb.Tx) error {
		tx.AfterCommit(func() { order = append(order, "hook") })
		return put(ctx, tx, "a", 1)
	})
	_ = db.Tx(ctx, "fails", func(*sqlitedb.Tx) error { return errNope })
	_ = db.ReadTx(ctx, "reads", func(*sqlitedb.Tx) error { return nil })

	if len(infos) != 3 {
		t.Fatalf("observed %d transactions, want 3", len(infos))
	}
	if i := infos[0]; i.Name != "ok" || i.ReadOnly || i.Attempts != 1 || i.Err != nil || i.Total < i.Held || i.Total < i.Wait {
		t.Errorf("ok info = %+v", i)
	}
	if i := infos[1]; i.Name != "fails" || !errors.Is(i.Err, errNope) || i.Attempts != 1 {
		t.Errorf("fails info = %+v", i)
	}
	if i := infos[2]; i.Name != "reads" || !i.ReadOnly || i.Err != nil {
		t.Errorf("reads info = %+v", i)
	}
	if !slices.Equal(order, []string{"observer", "hook", "observer", "observer"}) {
		t.Errorf("order = %v, want observers before hooks", order)
	}
}

// busyError imitates a driver's busy error (modernc.org/sqlite has a Code method).
type busyError struct{}

func (busyError) Error() string { return "database is locked (5) (SQLITE_BUSY)" }
func (busyError) Code() int     { return 5 }

func TestTxBusyRetryFaultInjection(t *testing.T) {
	t.Parallel()
	errDisk := errors.New("disk on fire")
	tests := []struct {
		name         string
		maxAttempts  int
		faults       []error // returned by the commit hook, one per attempt
		wantAttempts int
		wantErr      func(error) bool
		wantRows     int
	}{
		{"busy twice then commit", 0, []error{busyError{}, busyError{}}, 3, func(err error) bool { return err == nil }, 1},
		{"busy until exhausted", 3, []error{busyError{}, busyError{}, busyError{}, busyError{}}, 3, sqlitedb.IsBusy, 0},
		{"no retry for other errors", 0, []error{errDisk}, 1, func(err error) bool { return errors.Is(err, errDisk) }, 0},
		{"retry disabled", 1, []error{busyError{}}, 1, sqlitedb.IsBusy, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var info sqlitedb.TxInfo
			opts := []sqlitedb.Option{sqlitedb.WithObserver(func(i sqlitedb.TxInfo) { info = i })}
			if tt.maxAttempts != 0 {
				opts = append(opts, sqlitedb.WithMaxAttempts(tt.maxAttempts))
			}
			db := openDB(t, opts...)
			ctx := t.Context()
			calls, retries := 0, 0
			sqlitedb.SetBeforeCommit(db, func(string) error {
				calls++
				if calls <= len(tt.faults) {
					return tt.faults[calls-1]
				}
				return nil
			})
			sqlitedb.SetOnRetry(db, func(name string, attempt int, err error) {
				retries++
				if name != tt.name || attempt != retries || !sqlitedb.IsBusy(err) {
					t.Errorf("retry hook(%q, %d, %v)", name, attempt, err)
				}
			})
			var slept []time.Duration
			sqlitedb.SetSleep(db, func(_ context.Context, d time.Duration) error {
				slept = append(slept, d)
				return nil
			})
			hooks := 0
			err := db.Tx(ctx, tt.name, func(tx *sqlitedb.Tx) error {
				tx.AfterCommit(func() { hooks++ })
				return put(ctx, tx, "a", 1)
			})
			if !tt.wantErr(err) {
				t.Fatalf("Tx error = %v", err)
			}
			if info.Attempts != tt.wantAttempts || len(slept) != tt.wantAttempts-1 {
				t.Errorf("attempts = %d, sleeps = %d, want %d attempts", info.Attempts, len(slept), tt.wantAttempts)
			}
			if got := count(t.Context(), t, db.Read()); got != tt.wantRows {
				t.Errorf("rows = %d, want %d", got, tt.wantRows)
			}
			if want := tt.wantRows; hooks != want {
				t.Errorf("hooks ran %d times, want %d (only for the committed attempt)", hooks, want)
			}
		})
	}
}

func TestTxBusyRetryStopsOnContext(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	errStop := errors.New("stop")
	sqlitedb.SetBeforeCommit(db, func(string) error { return busyError{} })
	sqlitedb.SetSleep(db, func(context.Context, time.Duration) error { return errStop })
	err := db.Tx(ctx, "sleepy", func(*sqlitedb.Tx) error { return nil })
	if !errors.Is(err, errStop) || !sqlitedb.IsBusy(err) {
		t.Fatalf("Tx error = %v, want both the sleep error and the busy error", err)
	}
}

// TestTxBusyTwoWriters makes two DBs on the same file compete for the write
// lock: the second one's BEGIN IMMEDIATE fails with SQLITE_BUSY until the first
// commits, and its retry then succeeds.
func TestTxBusyTwoWriters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "shared.db")
	a, err := sqlitedb.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	createKV(t, a)
	var info sqlitedb.TxInfo
	b, err := sqlitedb.Open(ctx, path, sqlitedb.WithBusyTimeout(0), sqlitedb.WithMaxAttempts(100),
		sqlitedb.WithObserver(func(i sqlitedb.TxInfo) { info = i }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	holding := make(chan struct{})
	release := make(chan struct{})
	aDone := make(chan error, 1)
	go func() {
		aDone <- a.Tx(ctx, "holder", func(tx *sqlitedb.Tx) error {
			close(holding)
			<-release
			return put(ctx, tx, "a", 1)
		})
	}()
	<-holding

	var once sync.Once
	sqlitedb.SetOnRetry(b, func(string, int, error) { once.Do(func() { close(release) }) })
	sqlitedb.SetSleep(b, func(context.Context, time.Duration) error {
		// Let the holder finish before the retry, so the test needs no timing.
		if err := <-aDone; err != nil {
			t.Errorf("holder: %v", err)
		}
		aDone <- nil
		return nil
	})
	if err := b.Tx(ctx, "waiter", func(tx *sqlitedb.Tx) error { return put(ctx, tx, "b", 2) }); err != nil {
		t.Fatalf("waiter: %v", err)
	}
	if info.Attempts < 2 {
		t.Errorf("waiter attempts = %d, want a busy retry", info.Attempts)
	}
	if got := count(t.Context(), t, a.Read()); got != 2 {
		t.Errorf("rows = %d, want 2", got)
	}
}

func TestTxBusyTwoWritersExhausted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "shared.db")
	a, err := sqlitedb.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	createKV(t, a)
	b, err := sqlitedb.Open(ctx, path, sqlitedb.WithBusyTimeout(0), sqlitedb.WithMaxAttempts(2))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	sqlitedb.SetSleep(b, func(context.Context, time.Duration) error { return nil })

	err = a.Tx(ctx, "holder", func(*sqlitedb.Tx) error {
		return b.Tx(ctx, "waiter", func(*sqlitedb.Tx) error { return nil })
	})
	if !sqlitedb.IsBusy(err) {
		t.Fatalf("waiter error = %v, want busy", err)
	}
}

func TestTxConcurrent(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	if err := db.Tx(ctx, "seed", func(tx *sqlitedb.Tx) error { return put(ctx, tx, "n", 0) }); err != nil {
		t.Fatal(err)
	}
	const workers, each = 8, 20
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range each {
				err := db.Tx(ctx, "inc", func(tx *sqlitedb.Tx) error {
					_, err := tx.ExecContext(ctx, "UPDATE kv SET v = v + 1 WHERE k = 'n'")
					return err
				})
				if err != nil {
					t.Error(err)
					return
				}
				err = db.ReadTx(ctx, "peek", func(tx *sqlitedb.Tx) error {
					var v int
					return tx.QueryRowContext(ctx, "SELECT v FROM kv WHERE k = 'n'").Scan(&v)
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	var v int
	if err := db.Read().QueryRowContext(ctx, "SELECT v FROM kv WHERE k = 'n'").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != workers*each {
		t.Errorf("counter = %d, want %d", v, workers*each)
	}
}

func TestRetryDelay(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		attempt  int
		min, max time.Duration
	}{
		{1, 5 * time.Millisecond, 10 * time.Millisecond},
		{2, 10 * time.Millisecond, 20 * time.Millisecond},
		{4, 40 * time.Millisecond, 80 * time.Millisecond},
		{8, 500 * time.Millisecond, time.Second},
		{60, 500 * time.Millisecond, time.Second},
	} {
		for range 50 {
			if d := sqlitedb.RetryDelay(tt.attempt); d < tt.min || d > tt.max {
				t.Fatalf("RetryDelay(%d) = %v, want in [%v, %v]", tt.attempt, d, tt.min, tt.max)
			}
		}
	}
}
