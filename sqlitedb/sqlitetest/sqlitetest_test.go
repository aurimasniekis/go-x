package sqlitetest_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// recorder is a testing.TB that records errors instead of failing.
type recorder struct {
	testing.TB

	mu     sync.Mutex
	errors []string
	fatal  string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.mu.Lock()
	r.fatal = fmt.Sprintf(format, args...)
	r.mu.Unlock()
	panic(r)
}

func (r *recorder) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}

// slowTx runs a write transaction that keeps inserting rows until it has held
// the write lock for longer than hold. TxInfo.Held is measured with the real
// clock, so the transaction does real work instead of sleeping.
func slowTx(tb testing.TB, db *sqlitedb.DB, name string, hold time.Duration) {
	tb.Helper()
	ctx := tb.Context()
	err := db.Tx(ctx, name, func(tx *sqlitedb.Tx) error {
		if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS t (v INTEGER)"); err != nil {
			return err
		}
		for start := time.Now(); time.Since(start) <= hold; {
			if _, err := tx.ExecContext(ctx, "INSERT INTO t (v) VALUES (1)"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		tb.Fatalf("tx %q: %v", name, err)
	}
}

func TestGuard(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		opts      []sqlitetest.Option
		txName    string
		hold      time.Duration
		wantError bool
	}{
		{"slow write fails", []sqlitetest.Option{sqlitetest.TxMax(time.Millisecond)}, "slow", 5 * time.Millisecond, true},
		{"exempt", []sqlitetest.Option{sqlitetest.TxMax(time.Millisecond), sqlitetest.Exempt("seed"), sqlitetest.Exempt("other")}, "seed", 5 * time.Millisecond, false},
		{"guard off", []sqlitetest.Option{sqlitetest.TxMax(0)}, "slow", 5 * time.Millisecond, false},
		{"fast write passes", []sqlitetest.Option{sqlitetest.TxMax(time.Minute)}, "fast", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{TB: t}
			db := sqlitetest.Open(rec, tt.opts...)
			slowTx(t, db, tt.txName, tt.hold)
			msgs := rec.messages()
			if got := len(msgs) > 0; got != tt.wantError {
				t.Fatalf("guard errors = %q, want error: %v", msgs, tt.wantError)
			}
			if tt.wantError && !strings.Contains(msgs[0], `"`+tt.txName+`"`) {
				t.Errorf("message %q does not name the transaction", msgs[0])
			}
		})
	}
}

func TestGuardIgnoresReadsAndFailures(t *testing.T) {
	t.Parallel()
	rec := &recorder{TB: t}
	db := sqlitetest.Open(rec, sqlitetest.TxMax(time.Nanosecond))
	ctx := t.Context()
	_ = db.ReadTx(ctx, "read", func(tx *sqlitedb.Tx) error {
		var n int
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n)
	})
	_ = db.Tx(ctx, "fails", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "SELECT * FROM missing")
		return err
	})
	if msgs := rec.messages(); len(msgs) != 0 {
		t.Fatalf("guard errors = %q, want none", msgs)
	}
}

func TestOpenOptions(t *testing.T) {
	t.Parallel()
	var seen []string
	db := sqlitetest.Open(t,
		sqlitetest.Name("custom.db"),
		sqlitetest.With(sqlitedb.WithObserver(func(i sqlitedb.TxInfo) { seen = append(seen, i.Name) })),
		nil,
	)
	if got := filepath.Base(db.Path()); got != "custom.db" {
		t.Errorf("file = %q, want custom.db", got)
	}
	if err := db.Tx(t.Context(), "noop", func(*sqlitedb.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "noop" {
		t.Errorf("user observer saw %v", seen)
	}
}

func TestOpenFails(t *testing.T) {
	t.Parallel()
	rec := &recorder{TB: t}
	func() {
		defer func() {
			if p := recover(); p != rec {
				panic(p)
			}
		}()
		sqlitetest.Open(rec, sqlitetest.With(sqlitedb.WithDriver("no-such-driver")))
	}()
	if !strings.Contains(rec.fatal, "unknown driver") {
		t.Errorf("Fatalf message = %q", rec.fatal)
	}
}

func TestDefaultLimit(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		env  string
		want time.Duration
	}{
		{"", sqlitetest.DefaultTxMax},
		{"2s", 2 * time.Second},
		{"garbage", sqlitetest.DefaultTxMax},
		{"-1s", sqlitetest.DefaultTxMax},
	} {
		want := tt.want
		if sqlitetest.RaceEnabled {
			want *= sqlitetest.RaceFactor
		}
		if got := sqlitetest.DefaultLimit(tt.env); got != want {
			t.Errorf("DefaultLimit(%q) = %v, want %v", tt.env, got, want)
		}
	}
}

func TestEnvOverride(t *testing.T) {
	t.Setenv(sqlitetest.EnvTxMax, "1ns")
	rec := &recorder{TB: t}
	db := sqlitetest.Open(rec)
	slowTx(t, db, "slow", time.Millisecond)
	if len(rec.messages()) == 0 {
		t.Error("a 1ns limit from the environment did not trip the guard")
	}
}
