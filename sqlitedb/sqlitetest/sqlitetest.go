// Package sqlitetest opens throwaway [sqlitedb] databases for tests and
// fails the test when a write transaction holds the write lock for too long.
//
// [Open] creates the database in the test's temporary directory, closes it at
// cleanup and installs a guard: every successful [sqlitedb.DB.Tx] whose
// [sqlitedb.TxInfo.Held] exceeds the limit ([TxMax], default [DefaultTxMax],
// the SQLITETEST_TX_MAX environment variable for slow machines) is reported
// with tb.Errorf, unless its name is exempt ([Exempt]). The guard keeps
// transactions short while they are still easy to change: a slow write
// transaction blocks every other writer in production.
//
// As with sqlitedb, the test registers the SQLite driver, usually with
// `import _ "modernc.org/sqlite"` in a _test.go file.
//
// A [Template] makes the schema and seed data of a store a one-time cost: it
// builds a database once and each test opens a copy. [CommitFault],
// [BusyRetry] and [ReadObserver] are fault and observation seams for testing
// the busy and failure paths of a store.
//
// Open is safe to call from parallel tests; each call gets its own database.
package sqlitetest

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// DefaultTxMax is the default longest time a successful write transaction may
// hold the write lock in a test. Binaries built with the race detector allow
// [RaceFactor] times as much.
const DefaultTxMax = 100 * time.Millisecond

// RaceFactor multiplies [DefaultTxMax] and the SQLITETEST_TX_MAX value when
// the race detector is on.
const RaceFactor = 5

// EnvTxMax is the environment variable that overrides [DefaultTxMax] (a
// time.ParseDuration value such as "500ms"); an explicit [TxMax] wins over it.
const EnvTxMax = "SQLITETEST_TX_MAX"

// Option configures [Open].
type Option func(*config)

type config struct {
	txMax    time.Duration
	txMaxSet bool
	exempt   []string
	name     string
	opts     []sqlitedb.Option
}

// TxMax sets the longest time a successful write transaction may hold the
// write lock. Zero or a negative value turns the guard off. It is used as
// given: neither the environment variable nor [RaceFactor] changes it.
func TxMax(d time.Duration) Option {
	return func(c *config) { c.txMax, c.txMaxSet = d, true }
}

// Exempt excludes the transactions with these names from the guard, such as
// a deliberately large seed or migration. It may be given more than once.
func Exempt(names ...string) Option {
	return func(c *config) { c.exempt = append(c.exempt, names...) }
}

// Name sets the database file name inside the test's temporary directory
// (default "test.db").
func Name(name string) Option { return func(c *config) { c.name = name } }

// With passes options to [sqlitedb.Open]. Observers given here run before the
// guard.
func With(opts ...sqlitedb.Option) Option {
	return func(c *config) { c.opts = append(c.opts, opts...) }
}

// Open opens a new database in tb.TempDir(), registers its Close with
// tb.Cleanup and installs the slow-transaction guard. It calls tb.Fatalf when
// the database cannot be opened.
func Open(tb testing.TB, opts ...Option) *sqlitedb.DB {
	tb.Helper()
	return open(tb, nil, opts)
}

func open(tb testing.TB, tpl *Template, opts []Option) *sqlitedb.DB {
	tb.Helper()
	c := config{name: "test.db"}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	limit := c.txMax
	if !c.txMaxSet {
		limit = defaultLimit(os.Getenv(EnvTxMax))
	}
	dbOpts := slices.Clone(c.opts)
	if limit > 0 {
		dbOpts = append(dbOpts, sqlitedb.WithObserver(guard(tb, limit, c.exempt)))
	}
	path := filepath.Join(tb.TempDir(), c.name)
	if tpl != nil {
		tpl.Seed(tb, path)
	}
	db, err := sqlitedb.Open(tb.Context(), path, dbOpts...)
	if err != nil {
		tb.Fatalf("sqlitetest: open: %v", err)
	}
	tb.Cleanup(func() {
		if err := db.Close(); err != nil {
			tb.Errorf("sqlitetest: close: %v", err)
		}
	})
	return db
}

func defaultLimit(env string) time.Duration {
	limit := DefaultTxMax
	if d, err := time.ParseDuration(env); err == nil && d > 0 {
		limit = d
	}
	if raceEnabled {
		limit *= RaceFactor
	}
	return limit
}

func guard(tb testing.TB, limit time.Duration, exempt []string) func(sqlitedb.TxInfo) {
	tb.Helper()
	return func(info sqlitedb.TxInfo) {
		if info.ReadOnly || info.Err != nil || info.Held <= limit || slices.Contains(exempt, info.Name) {
			return
		}
		tb.Errorf("sqlitetest: write transaction %q held the write lock for %s (limit %s); keep transactions short or exempt it",
			info.Name, info.Held, limit)
	}
}
