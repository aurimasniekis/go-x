package sqlstore_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
	"github.com/aurimasniekis/go-x/pki/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// newStore installs the table in db and returns a store over it.
func newStore(tb testing.TB, db *sqlitedb.DB, opts ...sqlstore.Option) *sqlstore.Store {
	tb.Helper()
	if err := sqlstore.Install(tb.Context(), db, opts...); err != nil {
		tb.Fatalf("Install: %v", err)
	}
	s, err := sqlstore.New(tb.Context(), db, opts...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	return s
}

func openDB(tb testing.TB, opts ...sqlitetest.Option) *sqlitedb.DB {
	tb.Helper()
	// Transactions that create a CA make keys, and a loaded machine is slow:
	// the time limit of sqlitetest does not fit these tests.
	return sqlitetest.Open(tb, append([]sqlitetest.Option{
		sqlitetest.TxMax(0),
		sqlitetest.With(sqlitedb.WithSynchronous(sqlitedb.SynchronousFull)),
	}, opts...)...)
}

// openFile opens path as one more process would.
func openFile(tb testing.TB, path string) *sqlitedb.DB {
	tb.Helper()
	db, err := sqlitedb.Open(tb.Context(), path,
		sqlitedb.WithSynchronous(sqlitedb.SynchronousFull), sqlitedb.WithBusyTimeout(30*time.Second))
	if err != nil {
		tb.Fatalf("Open: %v", err)
	}
	tb.Cleanup(func() { _ = db.Close() })
	return db
}

func newManager(tb testing.TB, s ca.Store, sealer ca.Sealer) *ca.Manager {
	tb.Helper()
	m, err := ca.New(s, sealer, ca.WithMinAnnounce(0))
	if err != nil {
		tb.Fatalf("ca.New: %v", err)
	}
	return m
}

func must(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func TestStore(t *testing.T) {
	t.Parallel()
	catest.Run(t, func(t *testing.T) ca.Store {
		t.Helper()
		return newStore(t, openDB(t))
	})
}

func TestTxViewStore(t *testing.T) {
	t.Parallel()
	// The suite saves concurrently, so the Querier is the pool, not one
	// transaction.
	catest.Run(t, func(t *testing.T) ca.Store {
		t.Helper()
		db := openDB(t)
		return newStore(t, db).InTx(db.Write())
	})
}

func TestReopen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "ca.db")
	sealer := catest.NewSealer()
	db := openFile(t, path)
	m := newManager(t, newStore(t, db), sealer)
	_, err := m.Create(t.Context(), "d", ca.Spec{})
	must(t, err)
	before, _, err := m.Roots(t.Context(), "d")
	must(t, err)
	must(t, db.Close())

	again := newManager(t, newStore(t, openFile(t, path)), sealer)
	after, _, err := again.Roots(t.Context(), "d")
	must(t, err)
	if len(before) != 1 || len(after) != 1 || !before[0].Equal(after[0]) {
		t.Fatalf("roots changed over a restart: %d, %d", len(before), len(after))
	}
	_, err = again.Certificate(t.Context(), "d", "a.test")
	must(t, err)
}

var errRollback = errors.New("roll back")

func TestTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	s := newStore(t, db)

	save := func(end error) error {
		return db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
			if err := s.SaveTx(ctx, tx, "d", []byte("one"), 0); err != nil {
				return err
			}
			doc, version, err := s.LoadTx(ctx, tx, "d")
			if err != nil || string(doc) != "one" || version < 1 {
				return fmt.Errorf("the transaction does not see its save: %q, %d, %w", doc, version, err)
			}
			domains, err := s.DomainsTx(ctx, tx)
			if err != nil || !slices.Equal(domains, []string{"d"}) {
				return fmt.Errorf("DomainsTx = %q, %w", domains, err)
			}
			// Nobody else sees it before the commit.
			if _, version, err := s.Load(ctx, "d"); err != nil || version != 0 {
				return fmt.Errorf("outside the transaction: version %d, %w", version, err)
			}
			return end
		})
	}
	if err := save(errRollback); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	if _, version, err := s.Load(ctx, "d"); err != nil || version != 0 {
		t.Fatalf("after the rollback: version %d, %v", version, err)
	}
	must(t, save(nil))
	if doc, version, err := s.Load(ctx, "d"); err != nil || string(doc) != "one" || version < 1 {
		t.Fatalf("after the commit: %q, %d, %v", doc, version, err)
	}
}

func TestManagerInTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	s := newStore(t, db)
	sealer := catest.NewSealer()
	_, err := db.Write().ExecContext(ctx, "CREATE TABLE tenants (name TEXT PRIMARY KEY) STRICT")
	must(t, err)

	count := func() (n int) {
		t.Helper()
		must(t, db.Read().QueryRowContext(ctx, "SELECT COUNT(*) FROM tenants").Scan(&n))
		return n
	}
	create := func(end error) error {
		return db.Tx(ctx, "tenant.create", func(tx *sqlitedb.Tx) error {
			if _, err := tx.ExecContext(ctx, "INSERT INTO tenants (name) VALUES ('acme')"); err != nil {
				return err
			}
			if _, err := newManager(t, s.InTx(tx), sealer).Create(ctx, "acme", ca.Spec{}); err != nil {
				return err
			}
			return end
		})
	}
	long := newManager(t, s, sealer)
	if err := create(errRollback); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	if _, _, err := long.Roots(ctx, "acme"); !errors.Is(err, ca.ErrUnknownDomain) || count() != 0 {
		t.Fatalf("after the rollback: %v, %d tenants", err, count())
	}
	must(t, create(nil))
	roots, _, err := long.Roots(ctx, "acme")
	must(t, err)
	if len(roots) != 1 || count() != 1 {
		t.Fatalf("after the commit: %d roots, %d tenants", len(roots), count())
	}

	// A revocation rolls back with its transaction, and commits with it.
	revoke := func(end error) error {
		return db.Tx(ctx, "tenant.revoke", func(tx *sqlitedb.Tx) error {
			if err := newManager(t, s.InTx(tx), sealer).Revoke(ctx, "acme", 1, "test"); err != nil {
				return err
			}
			return end
		})
	}
	state := func() ca.State {
		t.Helper()
		must(t, long.Reload(ctx, "acme"))
		gens, err := long.Generations(ctx, "acme")
		must(t, err)
		return gens[0].State
	}
	if err := revoke(errRollback); !errors.Is(err, errRollback) || state() != ca.Active {
		t.Fatalf("after the rollback: %v, %s", err, state())
	}
	must(t, revoke(nil))
	if got := state(); got != ca.Revoked {
		t.Fatalf("after the commit: %s", got)
	}
}

// revoke revokes generation 2, reloading for as long as others get in first.
func revoke(ctx context.Context, m *ca.Manager) error {
	for {
		if err := m.Reload(ctx, "d"); err != nil {
			return err
		}
		err := m.Revoke(ctx, "d", 2, "test")
		// The active root cross-signed generation 2: the revocation is saved,
		// and Revoke says that the key is still accepted through it.
		if errors.Is(err, ca.ErrStillTrusted) {
			return nil
		}
		if !errors.Is(err, ca.ErrConflict) {
			return err
		}
	}
}

func TestStaleWriterKeepsRevocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ca.db")
	sealer := catest.NewSealer()
	first := newManager(t, newStore(t, openFile(t, path)), sealer)
	second := newManager(t, newStore(t, openFile(t, path)), sealer)
	_, err := first.Create(ctx, "d", ca.Spec{})
	must(t, err)
	_, err = first.Announce(ctx, "d", ca.Spec{})
	must(t, err)
	must(t, second.Reload(ctx, "d"))

	must(t, revoke(ctx, first))
	// second still holds the document from before the revocation.
	if _, err := second.RenewIssuer(ctx, "d"); !errors.Is(err, ca.ErrConflict) {
		t.Fatalf("RenewIssuer with an old document = %v, want ErrConflict", err)
	}
	must(t, second.Reload(ctx, "d"))
	_, err = second.RenewIssuer(ctx, "d")
	must(t, err)
	gens, err := second.Generations(ctx, "d")
	must(t, err)
	if gens[1].State != ca.Revoked {
		t.Fatalf("generation 2 is %s after a later change", gens[1].State)
	}
}

func TestConcurrentRevocation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ca.db")
	sealer := catest.NewSealer()
	stores := []*sqlstore.Store{newStore(t, openFile(t, path)), newStore(t, openFile(t, path))}
	for round := range 10 {
		domain := "d"
		p := filepath.Join(t.TempDir(), fmt.Sprintf("%d.db", round))
		revoker := newManager(t, newStore(t, openFile(t, p)), sealer)
		renewer := newManager(t, newStore(t, openFile(t, p)), sealer)
		_, err := revoker.Create(ctx, domain, ca.Spec{})
		must(t, err)
		_, err = revoker.Announce(ctx, domain, ca.Spec{})
		must(t, err)
		must(t, renewer.Reload(ctx, domain))

		var wg sync.WaitGroup
		var revokeErr, renewErr error
		wg.Go(func() { revokeErr = revoke(ctx, revoker) })
		wg.Go(func() {
			for range 3 {
				if _, renewErr = renewer.RenewIssuer(ctx, domain); errors.Is(renewErr, ca.ErrConflict) {
					renewErr = renewer.Reload(ctx, domain)
				}
				if renewErr != nil {
					return
				}
			}
		})
		wg.Wait()
		must(t, revokeErr)
		must(t, renewErr)
		must(t, renewer.Reload(ctx, domain))
		gens, err := renewer.Generations(ctx, domain)
		must(t, err)
		if gens[1].State != ca.Revoked {
			t.Fatalf("round %d: generation 2 is %s", round, gens[1].State)
		}
	}

	// No update is lost: each writer adds its line to the newest document.
	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range errs {
		wg.Go(func() {
			s := stores[i%len(stores)]
			for {
				doc, version, err := s.Load(ctx, "lines")
				if err == nil {
					err = s.Save(ctx, "lines", fmt.Appendf(doc, "%d\n", i), version)
				}
				if !errors.Is(err, ca.ErrConflict) {
					errs[i] = err
					return
				}
			}
		})
	}
	wg.Wait()
	must(t, errors.Join(errs...))
	doc, _, err := stores[0].Load(ctx, "lines")
	must(t, err)
	if n := len(strings.Fields(string(doc))); n != len(errs) {
		t.Fatalf("%d lines, want %d", n, len(errs))
	}
}

// recordingSealer keeps what it was asked to seal, and what it returned.
type recordingSealer struct {
	ca.Sealer

	mu            sync.Mutex
	plain, sealed [][]byte
}

func (r *recordingSealer) Seal(aad, plaintext []byte) ([]byte, error) {
	out, err := r.Sealer.Seal(aad, plaintext)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.plain = append(r.plain, bytes.Clone(plaintext))
	r.sealed = append(r.sealed, bytes.Clone(out))
	return out, err
}

// noSealer seals nothing: it shows that the search finds a plain key.
type noSealer struct{}

func (noSealer) Seal(_, b []byte) ([]byte, error) { return bytes.Clone(b), nil }
func (noSealer) Open(_, b []byte) ([]byte, error) { return bytes.Clone(b), nil }

// found reports whether b is in data, raw or in an encoding that the document
// or a dump could use.
func found(data, b []byte) bool {
	return bytes.Contains(data, b) ||
		bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(b))) ||
		bytes.Contains(data, []byte(hex.EncodeToString(b)))
}

// databaseBytes returns the database file and its journals.
func databaseBytes(t *testing.T, dir string) []byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	var all []byte
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		must(t, err)
		all = append(all, b...)
	}
	return all
}

func TestNoPlainKeysInDatabase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		sealer ca.Sealer
		plain  bool
	}{
		{name: "sealed", sealer: catest.NewSealer()},
		{name: "control without sealing", sealer: noSealer{}, plain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dir := t.TempDir()
			db := openFile(t, filepath.Join(dir, "ca.db"))
			sealer := &recordingSealer{Sealer: tc.sealer}
			m := newManager(t, newStore(t, db), sealer)
			_, err := m.Create(ctx, "d", ca.Spec{})
			must(t, err)
			_, err = m.RenewIssuer(ctx, "d")
			must(t, err)
			_, err = m.Announce(ctx, "d", ca.Spec{})
			must(t, err)
			must(t, m.Activate(ctx, "d", 2))
			_, err = m.Request(ctx, "requested", ca.Spec{})
			must(t, err)
			if len(sealer.plain) < 4 {
				t.Fatalf("only %d keys were sealed", len(sealer.plain))
			}

			check := func(when string) {
				t.Helper()
				data := databaseBytes(t, dir)
				plain := 0
				for _, key := range sealer.plain {
					if found(data, key) {
						plain++
					}
				}
				if (plain > 0) != tc.plain {
					t.Errorf("%s: %d plain keys in the database files", when, plain)
				}
				// The newest key is still stored: the search sees the documents.
				if !found(data, sealer.sealed[len(sealer.sealed)-1]) {
					t.Errorf("%s: the sealed key is not in the database files", when)
				}
			}
			check("open, with the write-ahead log")
			must(t, db.Close())
			check("closed")
		})
	}
}

func TestInstallAndVerify(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	if err := sqlstore.Verify(ctx, db); !errors.Is(err, sqlitedb.ErrTableMissing) {
		t.Fatalf("Verify without the table = %v", err)
	}
	must(t, sqlstore.Install(ctx, db))
	must(t, sqlstore.Install(ctx, db))
	must(t, sqlstore.Verify(ctx, db))

	at := time.UnixMilli(1_700_000_000_000)
	s := newStore(t, db, sqlstore.WithTable("my_ca"), sqlstore.WithClock(func() time.Time { return at }))
	must(t, s.Save(ctx, "d", nil, 0))
	var updated int64
	must(t, db.Read().QueryRowContext(ctx, "SELECT updated_at FROM my_ca").Scan(&updated))
	if updated != at.UnixMilli() {
		t.Errorf("updated_at = %d", updated)
	}
	ddl, err := sqlstore.SchemaFor(sqlstore.WithTable("my_ca"))
	must(t, err)
	if !strings.Contains(ddl, "my_ca") || strings.Contains(ddl, sqlstore.DefaultTable) {
		t.Errorf("SchemaFor = %s", ddl)
	}

	_, err = db.Write().ExecContext(ctx, "CREATE TABLE other (domain TEXT PRIMARY KEY)")
	must(t, err)
	if err := sqlstore.Install(ctx, db, sqlstore.WithTable("other")); !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
		t.Errorf("Install over other columns = %v", err)
	}
	if err := sqlstore.Verify(ctx, db, sqlstore.WithTable("other")); !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
		t.Errorf("Verify of other columns = %v", err)
	}
}

func TestInvalidArguments(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	s := newStore(t, db)
	for name, f := range map[string]func() error{
		"nil db New":     func() error { _, err := sqlstore.New(ctx, nil); return err },
		"nil db Install": func() error { return sqlstore.Install(ctx, nil) },
		"nil db Verify":  func() error { return sqlstore.Verify(ctx, nil) },
		"nil clock":      func() error { _, err := sqlstore.New(ctx, db, sqlstore.WithClock(nil)); return err },
		"table name":     func() error { _, err := sqlstore.New(ctx, db, sqlstore.WithTable("a b")); return err },
		"long table name": func() error {
			_, err := sqlstore.SchemaFor(sqlstore.WithTable(strings.Repeat("a", 65)))
			return err
		},
		"Install option":  func() error { return sqlstore.Install(ctx, db, sqlstore.WithTable("1a")) },
		"Verify option":   func() error { return sqlstore.Verify(ctx, db, sqlstore.WithTable("")) },
		"nil q LoadTx":    func() error { _, _, err := s.LoadTx(ctx, nil, "d"); return err },
		"nil q SaveTx":    func() error { return s.SaveTx(ctx, nil, "d", nil, 0) },
		"nil q DomainsTx": func() error { _, err := s.DomainsTx(ctx, nil); return err },
	} {
		if err := f(); !errors.Is(err, sqlstore.ErrInvalidOption) {
			t.Errorf("%s: %v, want ErrInvalidOption", name, err)
		}
	}
	if _, err := sqlstore.New(ctx, db, nil); err != nil {
		t.Errorf("a nil Option: %v", err)
	}
}

func TestDatabaseErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	s, err := sqlstore.New(ctx, db) // no table
	must(t, err)
	if _, _, err := s.Load(ctx, "d"); err == nil || errors.Unwrap(err) == nil ||
		!strings.HasPrefix(err.Error(), `sqlstore: load "d": `) {
		t.Errorf("Load without a table = %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := s.Load(canceled, "d"); !errors.Is(err, context.Canceled) {
		t.Errorf("Load with a canceled context = %v", err)
	}
	if _, err := sqlstore.New(canceled, db); !errors.Is(err, context.Canceled) {
		t.Errorf("New with a canceled context = %v", err)
	}
	if err := s.Save(ctx, "d", nil, 0); err == nil || errors.Is(err, ca.ErrConflict) {
		t.Errorf("Save without a table = %v", err)
	}
	if err := s.Save(ctx, "d", nil, 1); err == nil || errors.Is(err, ca.ErrConflict) {
		t.Errorf("update without a table = %v", err)
	}
	if _, err := s.Domains(ctx); err == nil {
		t.Error("Domains without a table succeeded")
	}
}
