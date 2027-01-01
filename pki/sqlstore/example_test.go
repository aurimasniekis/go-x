package sqlstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
	"github.com/aurimasniekis/go-x/pki/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// exampleDB opens a database in a new temporary directory. A revocation must
// survive a power loss, so it syncs every commit.
func exampleDB(ctx context.Context) (*sqlitedb.DB, func()) {
	dir, err := os.MkdirTemp("", "sqlstore-example-")
	if err != nil {
		panic(err)
	}
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "ca.db"), sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
	if err != nil {
		panic(err)
	}
	return db, func() {
		_ = db.Close()
		_ = os.RemoveAll(dir)
	}
}

// Keep the CAs of a ca.Manager in SQLite.
func Example() {
	ctx := context.Background()
	db, done := exampleDB(ctx)
	defer done()

	if err := sqlstore.Install(ctx, db); err != nil {
		fmt.Println(err)
		return
	}
	store, err := sqlstore.New(ctx, db)
	if err != nil {
		fmt.Println(err)
		return
	}
	// catest's Sealer is for examples and tests; use keyring's Sealer.
	m, err := ca.New(store, catest.NewSealer())
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := m.Create(ctx, "internal", ca.Spec{}); err != nil {
		fmt.Println(err)
		return
	}
	cert, err := m.Certificate(ctx, "internal", "db.internal")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cert.Leaf.DNSNames)
	// Output: [db.internal]
}

// Create a tenant and its CA in one transaction, with a Manager that lives
// only as long as the transaction. It has the options of the service's other
// Manager, and a maximum state age that makes it fail if it is kept.
func ExampleStore_InTx() {
	ctx := context.Background()
	db, done := exampleDB(ctx)
	defer done()
	_ = sqlstore.Install(ctx, db)
	store, _ := sqlstore.New(ctx, db)
	sealer := catest.NewSealer()
	// The options of every Manager of the service.
	shared := []ca.Option{ca.WithMinAnnounce(time.Hour)}
	_, _ = db.Write().ExecContext(ctx, "CREATE TABLE tenants (name TEXT PRIMARY KEY) STRICT")

	create := func(name string, then error) error {
		return db.Tx(ctx, "tenant.create", func(tx *sqlitedb.Tx) error {
			if _, err := tx.ExecContext(ctx, "INSERT INTO tenants (name) VALUES (?)", name); err != nil {
				return err
			}
			inTx, err := ca.New(store.InTx(tx), sealer,
				append(slices.Clone(shared), ca.WithMaxStateAge(time.Nanosecond))...)
			if err != nil {
				return err
			}
			if _, err := inTx.Create(ctx, name, ca.Spec{}); err != nil {
				return err
			}
			return then // a later step of the same transaction
		})
	}
	_ = create("failed", errors.New("quota exceeded"))
	_ = create("acme", nil)

	domains, err := store.Domains(ctx)
	fmt.Println(domains, err)
	// Output: [acme] <nil>
}

// A writer with an old document is refused.
func ExampleStore_Save() {
	ctx := context.Background()
	db, done := exampleDB(ctx)
	defer done()
	_ = sqlstore.Install(ctx, db)
	store, _ := sqlstore.New(ctx, db)

	fmt.Println(store.Save(ctx, "d", []byte("first"), 0))
	err := store.Save(ctx, "d", []byte("late"), 0)
	fmt.Println(errors.Is(err, ca.ErrConflict))
	// Output:
	// <nil>
	// true
}

// Install fails when the table exists with other columns.
func ExampleInstall() {
	ctx := context.Background()
	db, done := exampleDB(ctx)
	defer done()
	_, _ = db.Write().ExecContext(ctx, "CREATE TABLE pki_ca_domains (domain TEXT PRIMARY KEY)")
	err := sqlstore.Install(ctx, db)
	fmt.Println(errors.Is(err, sqlitedb.ErrSchemaMismatch))
	// Output: true
}
