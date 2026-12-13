package sqlitedb_test

import (
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// plainDriver wraps the SQLite driver and hides every optional interface:
// no driver.DriverContext, no ExecerContext or ConnPrepareContext on
// connections and no StmtExecContext on statements. sqlitedb must still set
// its pragmas through the oldest database/sql driver API.
type plainDriver struct{ inner driver.Driver }

func (d plainDriver) Open(name string) (driver.Conn, error) {
	c, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return plainConn{c}, nil
}

type plainConn struct{ c driver.Conn }

func (p plainConn) Prepare(q string) (driver.Stmt, error) {
	s, err := p.c.Prepare(q)
	if err != nil {
		return nil, err
	}
	return plainStmt{s}, nil
}
func (p plainConn) Close() error { return p.c.Close() }

func (p plainConn) Begin() (driver.Tx, error) {
	return p.c.Begin() //nolint:staticcheck // the point is the old API
}

type plainStmt struct{ s driver.Stmt }

func (p plainStmt) Close() error  { return p.s.Close() }
func (p plainStmt) NumInput() int { return p.s.NumInput() }

func (p plainStmt) Exec(args []driver.Value) (driver.Result, error) {
	return p.s.Exec(args) //nolint:staticcheck // the point is the old API
}

func (p plainStmt) Query(args []driver.Value) (driver.Rows, error) {
	return p.s.Query(args) //nolint:staticcheck // the point is the old API
}

var registerPlain = sync.OnceFunc(func() {
	probe, err := sql.Open("sqlite", "")
	if err != nil {
		panic(err)
	}
	sql.Register("sqlitedb-test-plain", plainDriver{probe.Driver()})
	_ = probe.Close()
})

func TestOldDriverAPI(t *testing.T) {
	t.Parallel()
	registerPlain()
	db, err := sqlitedb.Open(t.Context(), filepath.Join(t.TempDir(), "plain.db"),
		sqlitedb.WithDriver("sqlitedb-test-plain"), sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	createKV(t, db)
	ctx := t.Context()
	if err := db.Tx(ctx, "plain", func(tx *sqlitedb.Tx) error { return put(ctx, tx, "a", 1) }); err != nil {
		t.Fatalf("Tx: %v", err)
	}
	if got := pragma(t, db.Read(), "synchronous"); got != "2" {
		t.Errorf("synchronous = %q, want 2", got)
	}
	if got := pragma(t, db.Read(), "query_only"); got != "1" {
		t.Errorf("query_only = %q, want 1", got)
	}
	if got := count(t.Context(), t, db.Read()); got != 1 {
		t.Errorf("rows = %d, want 1", got)
	}
}
