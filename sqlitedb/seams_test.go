package sqlitedb_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestWithClockAndNow(t *testing.T) {
	t.Parallel()
	want := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	for name, opt := range map[string]sqlitedb.Option{
		"WithClock": sqlitedb.WithClock(func() time.Time { return want }),
		"WithNow":   sqlitedb.WithNow(func() time.Time { return want }),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t, opt)
			err := db.Tx(t.Context(), "now", func(tx *sqlitedb.Tx) error {
				if !tx.Now().Equal(want) {
					t.Errorf("Now = %v, want %v", tx.Now(), want)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReadObserver(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen, seenTwice []string
	db := openDB(t,
		sqlitedb.WithReadObserver(func(q string) { mu.Lock(); seen = append(seen, q); mu.Unlock() }),
		sqlitedb.WithReadObserver(func(q string) { mu.Lock(); seenTwice = append(seenTwice, q); mu.Unlock() }),
		sqlitedb.WithReadObserver(nil),
	)
	ctx := t.Context()
	err := db.Tx(ctx, "write", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO kv (k, v) VALUES ('a', 1)")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.ReadTx(ctx, "read", func(tx *sqlitedb.Tx) error {
		var v int
		if err := tx.QueryRowContext(ctx, "SELECT v FROM kv WHERE k = 'a'").Scan(&v); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT k FROM kv")
		if err != nil {
			return err
		}
		_ = rows.Close()
		st, err := tx.PrepareContext(ctx, "SELECT count(*) FROM kv")
		if err != nil {
			return err
		}
		_ = st.Close()
		_, err = tx.ExecContext(ctx, "SELECT 1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"SELECT v FROM kv WHERE k = 'a'", "SELECT k FROM kv", "SELECT count(*) FROM kv", "SELECT 1"}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != len(want) || len(seenTwice) != len(want) {
		t.Fatalf("observed %q and %q, want %q (writes are not observed)", seen, seenTwice, want)
	}
	for i := range want {
		if seen[i] != want[i] || seenTwice[i] != want[i] {
			t.Errorf("query %d = %q / %q, want %q", i, seen[i], seenTwice[i], want[i])
		}
	}
}

// errBusyCode is SQLITE_BUSY.
var errBusyCode = codeError{5, "database is locked"}

func TestCommitFaultAndBusyRetry(t *testing.T) {
	t.Parallel()
	type retry struct {
		name    string
		attempt int
	}
	tests := []struct {
		name         string
		failures     int
		fault        error
		maxAttempts  int
		wantErr      bool
		wantAttempts int
		wantRetries  int
	}{
		{"busy then success", 1, errBusyCode, 5, false, 2, 1},
		{"busy until attempts run out", 10, errBusyCode, 3, true, 3, 2},
		{"other error is not retried", 1, errors.New("boom"), 5, true, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			faults := 0
			var retries []retry
			var info sqlitedb.TxInfo
			db := openDB(t,
				sqlitedb.WithMaxAttempts(tt.maxAttempts),
				sqlitedb.WithCommitFault(func(string) error {
					mu.Lock()
					defer mu.Unlock()
					if faults < tt.failures {
						faults++
						return tt.fault
					}
					return nil
				}),
				sqlitedb.WithBusyRetry(func(name string, attempt int, _ error) {
					mu.Lock()
					defer mu.Unlock()
					retries = append(retries, retry{name, attempt})
				}),
				sqlitedb.WithObserver(func(i sqlitedb.TxInfo) { info = i }),
			)
			sqlitedb.SetSleep(db, func(context.Context, time.Duration) error { return nil })
			err := db.Tx(t.Context(), "faulty", func(*sqlitedb.Tx) error { return nil })
			if (err != nil) != tt.wantErr {
				t.Fatalf("Tx = %v, want error: %v", err, tt.wantErr)
			}
			if info.Attempts != tt.wantAttempts || len(retries) != tt.wantRetries {
				t.Errorf("attempts = %d, retries = %v, want %d attempts, %d retries", info.Attempts, retries, tt.wantAttempts, tt.wantRetries)
			}
			for i, r := range retries {
				if r.name != "faulty" || r.attempt != i+1 {
					t.Errorf("retry %d = %+v", i, r)
				}
			}
		})
	}
}
