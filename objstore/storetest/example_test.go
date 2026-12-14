package storetest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/objstore/storetest"
)

// Run puts a store through the shared conformance cases. Give it a function
// that returns a fresh empty store for each case; here a local directory in
// the test's temporary space. Use it from a test, as below.
func ExampleRun() {
	_ = func(t *testing.T) {
		t.Helper()
		storetest.Run(t, func(t *testing.T) objstore.Store {
			t.Helper()
			s, err := objstore.NewLocal(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			return s
		})
	}
	// Output:
}
