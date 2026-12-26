package sqlitedb_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// lateCancel is a driver over the registered "sqlite" one that, for one armed
// statement, does what modernc.org/sqlite does when a context ends while a
// statement runs: the statement takes effect and the context's error is
// returned all the same.
type lateCancel struct {
	base driver.Driver

	mu           sync.Mutex
	query        string             // the armed statement; "" when disarmed
	cancel       context.CancelFunc // ends the caller's context
	failRollback bool               // the next ROLLBACK fails without running
}

var lateCancelDrivers atomic.Int64

// openLateCancel opens a database on its own lateCancel driver.
func openLateCancel(t *testing.T, opts ...sqlitedb.Option) (*sqlitedb.DB, *lateCancel) {
	t.Helper()
	probe, err := sql.Open("sqlite", "")
	if err != nil {
		t.Fatal(err)
	}
	d := &lateCancel{base: probe.Driver()}
	_ = probe.Close()
	name := fmt.Sprintf("sqlitedb-test-late-cancel-%d", lateCancelDrivers.Add(1))
	sql.Register(name, d)
	return openDB(t, append(opts, sqlitedb.WithDriver(name))...), d
}

func (d *lateCancel) arm(query string, cancel context.CancelFunc) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.query, d.cancel = query, cancel
}

// Open implements driver.Driver.
func (d *lateCancel) Open(name string) (driver.Conn, error) {
	c, err := d.base.Open(name)
	if err != nil {
		return nil, err
	}
	full, ok := c.(sqliteConn)
	if !ok {
		return nil, fmt.Errorf("unexpected connection type %T", c)
	}
	return lateCancelConn{sqliteConn: full, d: d}, nil
}

// sqliteConn is what the wrapped driver's connections must offer.
type sqliteConn interface {
	driver.Conn
	driver.ExecerContext
	driver.QueryerContext
}

type lateCancelConn struct {
	sqliteConn
	d *lateCancel
}

// ExecContext implements driver.ExecerContext.
func (c lateCancelConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	armed := c.d.query == q
	if armed {
		c.d.query = ""
	}
	failRollback := c.d.failRollback && q == "ROLLBACK"
	if failRollback {
		c.d.failRollback = false
	}
	cancel := c.d.cancel
	c.d.mu.Unlock()
	if failRollback {
		return nil, errors.New("rollback broke")
	}
	res, err := c.sqliteConn.ExecContext(ctx, q, args)
	if armed {
		cancel()
		// Like the driver, this reports only a context that can end.
		if err == nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return res, err
}

func TestContextEndsDuringBegin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		begin        string
		readOnly     bool
		failRollback bool
	}{
		{name: "Tx", begin: "BEGIN IMMEDIATE"},
		{name: "ReadTx", begin: "BEGIN", readOnly: true},
		{name: "Tx, rollback fails", begin: "BEGIN IMMEDIATE", failRollback: true},
		{name: "ReadTx, rollback fails", begin: "BEGIN", readOnly: true, failRollback: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var info sqlitedb.TxInfo
			// One reader, so that the second call reuses the connection.
			db, d := openLateCancel(t, sqlitedb.WithReaders(1),
				sqlitedb.WithObserver(func(i sqlitedb.TxInfo) { info = i }))
			run := db.Tx
			if tt.readOnly {
				run = db.ReadTx
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			d.arm(tt.begin, cancel)
			d.failRollback = tt.failRollback
			err := run(ctx, "canceled", func(*sqlitedb.Tx) error {
				t.Error("fn ran")
				return nil
			})
			if !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), `sqlitedb: tx "canceled": begin: `) {
				t.Fatalf("error = %v, want a begin error wrapping context.Canceled", err)
			}
			if info.Attempts != 1 {
				t.Errorf("attempts = %d, want 1", info.Attempts)
			}
			if err := run(t.Context(), "after", func(*sqlitedb.Tx) error { return nil }); err != nil {
				t.Fatalf("next transaction: %v", err)
			}
		})
	}
}

func TestContextEndsDuringCommit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		end      string
		readOnly bool
		wantRows int
	}{
		{name: "Tx", end: "COMMIT", wantRows: 1},
		{name: "ReadTx", end: "ROLLBACK", readOnly: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db, d := openLateCancel(t, sqlitedb.WithReaders(1))
			run := db.Tx
			if tt.readOnly {
				run = db.ReadTx
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var hooks []string
			err := run(ctx, "canceled", func(tx *sqlitedb.Tx) error {
				tx.AfterCommit(func() { hooks = append(hooks, "ran") })
				d.arm(tt.end, cancel)
				if tt.readOnly {
					return nil
				}
				return put(ctx, tx, "a", 1)
			})
			if err != nil {
				t.Fatalf("error = %v, want nil: the transaction ended", err)
			}
			if ctx.Err() == nil {
				t.Error("the context did not end")
			}
			if !slices.Equal(hooks, []string{"ran"}) {
				t.Errorf("hooks = %v, want one run", hooks)
			}
			if got := count(t.Context(), t, db.Read()); got != tt.wantRows {
				t.Errorf("rows = %d, want %d", got, tt.wantRows)
			}
		})
	}
}
