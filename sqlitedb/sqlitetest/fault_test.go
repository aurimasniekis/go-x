package sqlitetest_test

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestBusy(t *testing.T) {
	t.Parallel()
	err := sqlitetest.Busy()
	if !sqlitedb.IsBusy(err) || sqlitedb.IsConstraint(err) {
		t.Errorf("Busy() = %v: IsBusy=%v", err, sqlitedb.IsBusy(err))
	}
}

// A commit fault that stops after two failures: the transaction is retried
// and BusyRetry sees each failed attempt.
func TestCommitFaultRetries(t *testing.T) {
	t.Parallel()
	var faults, retries atomic.Int32
	db := sqlitetest.Open(t,
		sqlitetest.CommitFault(func(string) error {
			if faults.Add(1) <= 2 {
				return sqlitetest.Busy()
			}
			return nil
		}),
		sqlitetest.BusyRetry(func(name string, attempt int, err error) {
			if name != "w" || int(retries.Add(1)) != attempt || !sqlitedb.IsBusy(err) {
				t.Errorf("retry %q attempt %d: %v", name, attempt, err)
			}
		}),
	)
	runs := 0
	if err := db.Tx(t.Context(), "w", func(*sqlitedb.Tx) error { runs++; return nil }); err != nil {
		t.Fatal(err)
	}
	if runs != 3 || retries.Load() != 2 {
		t.Errorf("function ran %d times, %d retries, want 3 and 2", runs, retries.Load())
	}
}

func TestCommitFaultFailure(t *testing.T) {
	t.Parallel()
	boom := errors.New("disk on fire")
	db := sqlitetest.Open(t, sqlitetest.CommitFault(func(string) error { return boom }))
	err := db.Tx(t.Context(), "w", func(*sqlitedb.Tx) error { return nil })
	if !errors.Is(err, boom) {
		t.Fatalf("Tx = %v, want the injected error", err)
	}
}

func TestReadObserverOption(t *testing.T) {
	t.Parallel()
	var got []string
	db := sqlitetest.Open(t, sqlitetest.ReadObserver(func(q string) { got = append(got, q) }))
	err := db.ReadTx(t.Context(), "r", func(tx *sqlitedb.Tx) error {
		var n int
		return tx.QueryRowContext(t.Context(), "SELECT 42").Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "SELECT 42" {
		t.Errorf("observed %q", got)
	}
}
