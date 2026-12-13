package sqlitetest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// A store test opens a fresh database per test. A slow seed is exempt from the
// guard; every other write transaction must stay under the limit.
func ExampleOpen() {
	// In a real test, t is the *testing.T of the test function.
	testStore := func(t *testing.T) {
		t.Helper()
		db := sqlitetest.Open(t, sqlitetest.Exempt("seed"))
		ctx := t.Context()
		if _, err := db.Write().ExecContext(ctx, "CREATE TABLE t (v INTEGER)"); err != nil {
			t.Fatal(err)
		}
		err := db.Tx(ctx, "insert", func(tx *sqlitedb.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO t (v) VALUES (1)")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	_ = testStore
	// Output:
}
