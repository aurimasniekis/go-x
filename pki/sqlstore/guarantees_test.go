package sqlstore_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
	"github.com/aurimasniekis/go-x/pki/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// testClock is a clock that the test moves.
type testClock struct {
	mu   sync.Mutex
	now  time.Time
	step time.Duration // added after every reading
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now
	c.now = c.now.Add(c.step)
	return now
}

func (c *testClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func TestDurability(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		level   sqlitedb.Synchronous
		durable bool
	}{
		{level: sqlitedb.SynchronousOff},
		{level: sqlitedb.SynchronousNormal},
		{level: sqlitedb.SynchronousFull, durable: true},
		{level: sqlitedb.SynchronousExtra, durable: true},
	} {
		t.Run(string(tc.level), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openDB(t, sqlitetest.With(sqlitedb.WithSynchronous(tc.level)))
			_, err := sqlstore.New(ctx, db)
			if tc.durable {
				must(t, err)
			} else if !errors.Is(err, sqlstore.ErrNotDurable) {
				t.Fatalf("New = %v, want ErrNotDurable", err)
			}
			_, err = sqlstore.New(ctx, db, sqlstore.WithWeakDurability())
			must(t, err)
		})
	}
}

// load returns the stored version of a domain.
func load(ctx context.Context, t *testing.T, s *sqlstore.Store, domain string) int64 {
	t.Helper()
	_, version, err := s.Load(ctx, domain)
	must(t, err)
	return version
}

func TestVersions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000)
	clock := &testClock{now: at}
	db := openDB(t)
	s := newStore(t, db, sqlstore.WithClock(clock.Now))
	updated := func() (ms int64) {
		t.Helper()
		must(t, db.Read().QueryRowContext(ctx, "SELECT updated_at FROM pki_ca_domains").Scan(&ms))
		return ms
	}
	save := func(now time.Time, want int64) {
		t.Helper()
		clock.Set(now)
		must(t, s.Save(ctx, "d", nil, load(ctx, t, s, "d")))
		if got := load(ctx, t, s, "d"); got != want || updated() != now.UnixMilli() {
			t.Fatalf("at %d: version %d, updated_at %d, want version %d", now.UnixMilli(), got, updated(), want)
		}
	}
	ms := at.UnixMilli()
	save(at, ms)
	save(at.Add(time.Second), ms+1000)
	// A clock that stands still or went back: one more.
	save(at.Add(time.Second), ms+1001)
	save(at, ms+1002)
	save(at.Add(time.Hour), ms+3_600_000)

	// A new row has at least version 1.
	clock.Set(time.UnixMilli(-5))
	must(t, s.Save(ctx, "old", nil, 0))
	if got := load(ctx, t, s, "old"); got != 1 {
		t.Fatalf("version before the epoch = %d", got)
	}
}

// A row that was deleted and made again is not the row an older writer read.
func TestDeletedAndCreatedAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ca.db")
	sealer := catest.NewSealer()
	clock := &testClock{now: time.UnixMilli(1_700_000_000_000), step: time.Second}
	db := openFile(t, path)
	s := newStore(t, db, sqlstore.WithClock(clock.Now))
	older := newManager(t, newStore(t, openFile(t, path), sqlstore.WithClock(clock.Now)), sealer)
	_, err := newManager(t, s, sealer).Create(ctx, "acme", ca.Spec{})
	must(t, err)
	_, _, err = older.Roots(ctx, "acme")
	must(t, err)

	_, err = db.Write().ExecContext(ctx, "DELETE FROM pki_ca_domains WHERE domain = 'acme'")
	must(t, err)
	again := newManager(t, s, sealer)
	_, err = again.Create(ctx, "acme", ca.Spec{})
	must(t, err)
	want, _, err := again.Roots(ctx, "acme")
	must(t, err)

	if _, err := older.RenewIssuer(ctx, "acme"); !errors.Is(err, ca.ErrConflict) {
		t.Fatalf("RenewIssuer over the new CA = %v, want ErrConflict", err)
	}
	must(t, older.Reload(ctx, "acme"))
	got, _, err := older.Roots(ctx, "acme")
	must(t, err)
	if len(got) != 1 || !got[0].Equal(want[0]) {
		t.Fatal("after Reload the older Manager still has the deleted CA")
	}
}

// A restored row does not reach the version a running Manager holds, so a
// later revocation is seen and kept.
func TestRestoredRowKeepsLaterRevocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ca.db")
	sealer := catest.NewSealer()
	clock := &testClock{now: time.UnixMilli(1_700_000_000_000), step: time.Second}
	db := openFile(t, path)
	s := newStore(t, db, sqlstore.WithClock(clock.Now))
	live := newManager(t, s, sealer)
	_, err := live.Create(ctx, "d", ca.Spec{})
	must(t, err)
	_, err = live.Announce(ctx, "d", ca.Spec{})
	must(t, err)
	doc, version, err := s.Load(ctx, "d")
	must(t, err)
	_, err = live.RenewIssuer(ctx, "d")
	must(t, err)
	_, err = db.Write().ExecContext(ctx, "UPDATE pki_ca_domains SET doc = ?, version = ?", doc, version)
	must(t, err)

	other := newManager(t, newStore(t, openFile(t, path), sqlstore.WithClock(clock.Now)), sealer)
	must(t, revoke(ctx, other))
	must(t, live.Reload(ctx, "d"))
	_, err = live.RenewIssuer(ctx, "d")
	must(t, err)
	gens, err := newManager(t, s, sealer).Generations(ctx, "d")
	must(t, err)
	if gens[1].State != ca.Revoked {
		t.Fatalf("generation 2 is %s", gens[1].State)
	}
}

// The recipe of the guide: reload whatever the transaction returned, also when
// the caller's context ended right after the commit, and keep ErrStillTrusted.
func TestRevokeRecipe(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	s := newStore(t, db)
	sealer := catest.NewSealer()
	m := newManager(t, s, sealer)
	_, err := m.Create(t.Context(), "acme", ca.Spec{})
	must(t, err)
	_, err = m.Certificate(t.Context(), "acme", "a.test")
	must(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	must(t, db.Tx(ctx, "tenant.remove", func(tx *sqlitedb.Tx) error {
		tx.AfterCommit(cancel) // the caller goes away
		return newManager(t, s.InTx(tx), sealer).Revoke(ctx, "acme", 1, "tenant removed")
	}))
	if err := m.Reload(ctx, "acme"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Reload with the caller's context = %v", err)
	}
	// Without a reload the Manager goes on issuing.
	_, err = m.Certificate(t.Context(), "acme", "b.test")
	must(t, err)
	rctx, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer done()
	must(t, m.Reload(rctx, "acme"))
	if _, err := m.Certificate(t.Context(), "acme", "c.test"); !errors.Is(err, ca.ErrNoActive) {
		t.Fatalf("Certificate after the reload = %v, want ErrNoActive", err)
	}
}

// txOptions are the options of a Manager that lives for one transaction.
func txOptions(shared ...ca.Option) []ca.Option {
	return append(slices.Clone(shared), ca.WithMaxStateAge(time.Nanosecond))
}

func TestKeptTxManagerFailsClosed(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]error{"commit": nil, "rollback": errRollback} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openDB(t)
			s := newStore(t, db)
			var kept *ca.Manager
			err := db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
				var err error
				kept, err = ca.New(s.InTx(tx), catest.NewSealer(), txOptions(ca.WithMinAnnounce(0))...)
				if err != nil {
					return err
				}
				// Lifecycle changes work inside the transaction.
				if _, err := kept.Create(ctx, "acme", ca.Spec{}); err != nil {
					return err
				}
				if _, err := kept.Announce(ctx, "acme", ca.Spec{}); err != nil {
					return err
				}
				if err := kept.Activate(ctx, "acme", 2); err != nil {
					return err
				}
				return end
			})
			if !errors.Is(err, end) {
				t.Fatal(err)
			}
			if _, err := kept.Certificate(ctx, "acme", "a.test"); !errors.Is(err, ca.ErrStale) {
				t.Errorf("Certificate = %v, want ErrStale", err)
			}
			if _, _, err := kept.Roots(ctx, "acme"); !errors.Is(err, ca.ErrStale) {
				t.Errorf("Roots = %v, want ErrStale", err)
			}
			if _, err := kept.Generations(ctx, "acme"); !errors.Is(err, ca.ErrStale) {
				t.Errorf("Generations = %v, want ErrStale", err)
			}
		})
	}
}

// The state age is measured with the Manager's clock: one that stands still
// keeps a kept Manager usable, as the guide says.
func TestKeptTxManagerFrozenClock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	s := newStore(t, db)
	clock := &testClock{now: time.Now()}
	var kept *ca.Manager
	err := db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
		var err error
		kept, err = ca.New(s.InTx(tx), catest.NewSealer(), txOptions(ca.WithClock(clock.Now))...)
		if err != nil {
			return err
		}
		if _, err := kept.Create(ctx, "acme", ca.Spec{}); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	if _, _, err := kept.Roots(ctx, "acme"); err != nil {
		t.Errorf("Roots with a frozen clock = %v", err)
	}
	clock.Set(clock.Now().Add(time.Second))
	if _, _, err := kept.Roots(ctx, "acme"); !errors.Is(err, ca.ErrStale) {
		t.Errorf("Roots after the clock moved = %v, want ErrStale", err)
	}
}

// A recorder whose sink writes through the transaction commits and rolls back
// with the change, and the shared options apply inside the transaction.
func TestTxManagerOptions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	s := newStore(t, db)
	sealer := catest.NewSealer()
	_, err := db.Write().ExecContext(ctx, "CREATE TABLE events (action TEXT NOT NULL) STRICT")
	must(t, err)
	events := func() (n int) {
		t.Helper()
		must(t, db.Read().QueryRowContext(ctx, "SELECT COUNT(*) FROM events").Scan(&n))
		return n
	}
	clock := &testClock{now: time.Now()}
	shared := []ca.Option{ca.WithClock(clock.Now), ca.WithMinAnnounce(time.Hour)}
	change := func(end error, f func(*ca.Manager) error) error {
		return db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
			rec := audit.New(audit.SinkFunc(func(ctx context.Context, e audit.Event) error {
				_, err := tx.ExecContext(ctx, "INSERT INTO events (action) VALUES (?)", e.Action)
				return err
			}))
			m, err := ca.New(s.InTx(tx), sealer, txOptions(append(shared, ca.WithRecorder(rec))...)...)
			if err != nil {
				return err
			}
			if err := f(m); err != nil {
				return err
			}
			return end
		})
	}
	create := func(m *ca.Manager) error {
		if _, err := m.Create(ctx, "d", ca.Spec{}); err != nil {
			return err
		}
		_, err := m.Announce(ctx, "d", ca.Spec{})
		return err
	}
	if err := change(errRollback, create); !errors.Is(err, errRollback) || events() != 0 {
		t.Fatalf("after the rollback: %v, %d events", err, events())
	}
	must(t, change(nil, create))
	if n := events(); n != 2 {
		t.Fatalf("after the commit: %d events", n)
	}
	err = change(nil, func(m *ca.Manager) error { return m.Activate(ctx, "d", 2) })
	if !errors.Is(err, ca.ErrTooEarly) {
		t.Fatalf("Activate before the announce time = %v, want ErrTooEarly", err)
	}
}

// Saving through another Manager inside the transaction waits for the writer
// that the transaction holds, until the context ends.
func TestOtherManagerInsideTransactionBlocks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	s := newStore(t, db)
	long := newManager(t, s, catest.NewSealer())
	_, err := long.Create(ctx, "d", ca.Spec{})
	must(t, err)
	err = db.Tx(ctx, "test", func(*sqlitedb.Tx) error {
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		_, err := long.RenewIssuer(short, "d")
		return err
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RenewIssuer inside a transaction = %v, want DeadlineExceeded", err)
	}
}

func TestBadVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	// A table made by hand without STRICT and CHECK passes Verify.
	_, err := db.Write().ExecContext(ctx, "CREATE TABLE pki_ca_domains (domain TEXT NOT NULL PRIMARY KEY, "+
		"version INTEGER NOT NULL, doc BLOB NOT NULL, updated_at INTEGER NOT NULL)")
	must(t, err)
	must(t, sqlstore.Verify(ctx, db))
	s, err := sqlstore.New(ctx, db)
	must(t, err)
	for _, version := range []int{0, -1} {
		_, err := db.Write().ExecContext(ctx, "INSERT OR REPLACE INTO pki_ca_domains VALUES ('d', ?, x'00', 0)", version)
		must(t, err)
		if _, _, err := s.Load(ctx, "d"); !errors.Is(err, ca.ErrCorrupt) {
			t.Errorf("Load of version %d = %v, want ErrCorrupt", version, err)
		}
	}
}

func TestSchemaChecks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	newStore(t, db)
	for name, values := range map[string]string{
		"version 0":      "('d', 0, x'00', 0)",
		"text as doc":    "('d', 1, 'text', 0)", // STRICT
		"text as time":   "('d', 1, x'00', 'now')",
		"float overflow": "('d', 9223372036854775808, x'00', 0)",
	} {
		if _, err := db.Write().ExecContext(ctx, "INSERT INTO pki_ca_domains VALUES "+values); err == nil {
			t.Errorf("%s: inserted", name)
		}
	}
	// Names that pass WithTable but not SQLite.
	for _, name := range []string{"order", "sqlite_ca"} {
		if err := sqlstore.Install(ctx, db, sqlstore.WithTable(name)); err == nil {
			t.Errorf("Install of table %q succeeded", name)
		}
	}
}

// Save runs in a transaction: when its commit fails, nothing is saved.
func TestSaveIsATransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	failed := errors.New("commit failed")
	s := newStore(t, openDB(t, sqlitetest.CommitFault(func(name string) error {
		if name == "sqlstore.save" {
			return failed
		}
		return nil
	})))
	if err := s.Save(ctx, "d", []byte("x"), 0); !errors.Is(err, failed) {
		t.Fatalf("Save = %v", err)
	}
	if got := load(ctx, t, s, "d"); got != 0 {
		t.Fatalf("saved without a commit: version %d", got)
	}
}

func TestTxViewReadsInsideTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	s := newStore(t, db)
	must(t, db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
		m, err := ca.New(s.InTx(tx), catest.NewSealer(), txOptions()...)
		if err != nil {
			return err
		}
		if _, err := m.Create(ctx, "d", ca.Spec{}); err != nil {
			return err
		}
		// The second change reads what the first one wrote.
		if _, err := m.Announce(ctx, "d", ca.Spec{}); err != nil {
			return err
		}
		domains, err := s.InTx(tx).Domains(ctx)
		if err == nil && !slices.Equal(domains, []string{"d"}) {
			t.Errorf("Domains inside the transaction = %q", domains)
		}
		return err
	}))
}

func TestDomainsOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newStore(t, openDB(t))
	for _, d := range []string{"b", "é", "a", "B"} {
		must(t, s.Save(ctx, d, nil, 0))
	}
	got, err := s.Domains(ctx)
	must(t, err)
	if want := []string{"B", "a", "b", "é"}; !slices.Equal(got, want) {
		t.Fatalf("Domains = %q, want %q", got, want)
	}
}
