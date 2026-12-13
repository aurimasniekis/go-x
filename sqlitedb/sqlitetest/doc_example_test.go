package sqlitetest_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// Migrate and seed once, copy per test. Declare the template in a
// package-level variable of a _test.go file and open every test's database
// from it.
func ExampleTemplate() {
	tpl := sqlitetest.NewTemplate(func(ctx context.Context, db *sqlitedb.DB) error {
		_, err := db.Write().ExecContext(ctx, "CREATE TABLE notes (body TEXT NOT NULL); INSERT INTO notes VALUES ('seed')")
		return err
	})

	// In a real test, t is the *testing.T of the test function.
	testNotes := func(t *testing.T) {
		t.Helper()
		db := tpl.Open(t)
		var n int
		if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM notes").Scan(&n); err != nil || n != 1 {
			t.Fatalf("notes = %d, %v", n, err)
		}
	}
	_ = testNotes
	fmt.Println("builds before first test:", tpl.Builds())
	// Output: builds before first test: 0
}

// Fail the first two commits as a busy writer would: the transaction is
// retried and succeeds on the third attempt.
func ExampleCommitFault() {
	// In a real test, t is the *testing.T of the test function.
	testRetry := func(t *testing.T) {
		t.Helper()
		failures := 2
		db := sqlitetest.Open(t, sqlitetest.CommitFault(func(string) error {
			if failures > 0 {
				failures--
				return sqlitetest.Busy()
			}
			return nil
		}))
		err := db.Tx(t.Context(), "w", func(*sqlitedb.Tx) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	_ = testRetry
	fmt.Println(sqlitedb.IsBusy(sqlitetest.Busy()))
	// Output: true
}
