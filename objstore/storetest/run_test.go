package storetest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/objstore/storetest"
)

// TestRunLocal checks the suite against the local store; objstore's own tests
// run it against S3 as well.
func TestRunLocal(t *testing.T) {
	t.Parallel()
	storetest.Run(t, func(t *testing.T) objstore.Store {
		t.Helper()
		s, err := objstore.NewLocal(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return s
	})
}
