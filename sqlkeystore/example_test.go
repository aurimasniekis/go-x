package sqlkeystore_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlkeystore"
)

// openExample opens a throwaway database with the key store's tables.
// Real programs open their own database once at startup.
func openExample(ctx context.Context) (db *sqlitedb.DB, cleanup func()) {
	dir, err := os.MkdirTemp("", "sqlkeystore-example-")
	if err != nil {
		panic(err)
	}
	db, err = sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		panic(err)
	}
	if err := sqlkeystore.Install(ctx, db); err != nil {
		panic(err)
	}
	return db, func() { _ = db.Close(); _ = os.RemoveAll(dir) }
}

// exampleKEK stands in for a key-encryption key loaded from a key file or
// a secret store. Never put a real KEK in source code.
func exampleKEK() []byte { return bytes.Repeat([]byte{0x5c}, keyring.KEKSize) }

// Check tables that were created by your own migrations, or use other table
// names for the store.
func ExampleVerify() {
	ctx := context.Background()
	db, cleanup := openExample(ctx)
	defer cleanup()

	fmt.Println("default tables:", sqlkeystore.Verify(ctx, db))

	tables := sqlkeystore.Tables{Keys: "app_keys", Canary: "app_canary"}
	fmt.Println("app tables before:", tables.Verify(ctx, db) != nil)
	if err := tables.Install(ctx, db); err != nil {
		panic(err)
	}
	_ = sqlkeystore.New(db, sqlkeystore.WithTables(tables))
	fmt.Println("app tables after:", tables.Verify(ctx, db))
	// Output:
	// default tables: <nil>
	// app tables before: true
	// app tables after: <nil>
}

// Keep a keyring's keys in SQLite: install the tables, then pass the store
// to keyring.Load.
func Example() {
	ctx := context.Background()
	db, cleanup := openExample(ctx)
	defer cleanup()

	wrapper, err := keyring.NewLocalWrapper(exampleKEK())
	if err != nil {
		panic(err)
	}
	kr, err := keyring.Load(ctx, sqlkeystore.New(db), wrapper, []keyring.Purpose{"field"})
	if err != nil {
		panic(err)
	}
	sealed, err := kr.Seal("field", keyring.AAD("users", "totp", "u1"), []byte("JBSWY3DPEHPK3PXP"))
	if err != nil {
		panic(err)
	}
	version, _ := keyring.SealedVersion(sealed)
	fmt.Println("sealed with version", version)

	// A second keyring over the same database loads the same key.
	again, err := keyring.Load(ctx, sqlkeystore.New(db), wrapper, []keyring.Purpose{"field"})
	if err != nil {
		panic(err)
	}
	plaintext, err := again.Open("field", keyring.AAD("users", "totp", "u1"), sealed)
	fmt.Println(string(plaintext), err)
	// Output:
	// sealed with version 1
	// JBSWY3DPEHPK3PXP <nil>
}

// After a rotation, reseal a column in batches until Report.Done, then
// retire the old version.
func ExampleResealColumns() {
	ctx := context.Background()
	db, cleanup := openExample(ctx)
	defer cleanup()
	wrapper, err := keyring.NewLocalWrapper(exampleKEK())
	if err != nil {
		panic(err)
	}
	kr, err := keyring.Load(ctx, sqlkeystore.New(db), wrapper, []keyring.Purpose{"field"})
	if err != nil {
		panic(err)
	}

	// An application table with a sealed column, bound to its row by AAD.
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE users (id TEXT PRIMARY KEY, totp BLOB)"); err != nil {
		panic(err)
	}
	for _, id := range []string{"u1", "u2", "u3"} {
		sealed, err := kr.Seal("field", keyring.AAD("users", "totp", id), []byte("secret-"+id))
		if err != nil {
			panic(err)
		}
		if _, err := db.Write().ExecContext(ctx, "INSERT INTO users VALUES (?, ?)", id, sealed); err != nil {
			panic(err)
		}
	}
	cols := []sqlkeystore.Column{{Table: "users", IDColumn: "id", BlobColumn: "totp", Purpose: "field"}}

	if _, err := kr.Rotate(ctx, "field"); err != nil {
		panic(err)
	}
	for {
		rep, err := sqlkeystore.ResealColumns(ctx, db, kr, cols, 2)
		if err != nil {
			panic(err)
		}
		fmt.Println("resealed", rep.Resealed, "in use", rep.InUse, "done", rep.Done)
		if rep.Done {
			break
		}
	}
	fmt.Println("retire version 1:", kr.Retire(ctx, "field", 1))
	// Output:
	// resealed 2 in use [{field 1 1} {field 2 2}] done false
	// resealed 1 in use [{field 2 3}] done true
	// retire version 1: <nil>
}

// Count the values sealed with each key version, for example before
// retiring one.
func ExampleVersionsInUse() {
	ctx := context.Background()
	db, cleanup := openExample(ctx)
	defer cleanup()
	wrapper, err := keyring.NewLocalWrapper(exampleKEK())
	if err != nil {
		panic(err)
	}
	kr, err := keyring.Load(ctx, sqlkeystore.New(db), wrapper, []keyring.Purpose{"field"})
	if err != nil {
		panic(err)
	}
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE users (id TEXT PRIMARY KEY, totp BLOB)"); err != nil {
		panic(err)
	}
	seal := func(id string) {
		sealed, err := kr.Seal("field", keyring.AAD("users", "totp", id), []byte("x"))
		if err != nil {
			panic(err)
		}
		if _, err := db.Write().ExecContext(ctx, "INSERT INTO users VALUES (?, ?)", id, sealed); err != nil {
			panic(err)
		}
	}
	seal("u1")
	if _, err := kr.Rotate(ctx, "field"); err != nil {
		panic(err)
	}
	seal("u2")
	seal("u3")

	usage, err := sqlkeystore.VersionsInUse(ctx, db, []sqlkeystore.Column{{Table: "users", IDColumn: "id", BlobColumn: "totp", Purpose: "field"}})
	if err != nil {
		panic(err)
	}
	for _, u := range usage {
		fmt.Printf("%s version %d: %d values\n", u.Purpose, u.Version, u.Count)
	}
	// Output:
	// field version 1: 1 values
	// field version 2: 2 values
}
