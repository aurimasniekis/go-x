package wsservertest_test

import (
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/wsserver"
	"github.com/aurimasniekis/go-x/wsserver/wsservertest"
)

// Run the suite from the store's own tests, with a function that returns an
// empty store.
func ExampleRun() {
	testStore := func(t *testing.T) {
		t.Helper()
		wsservertest.Run(t, func(*testing.T) wsserver.TicketStore {
			return wsserver.NewMemoryTicketStore(nil)
		})
	}
	fmt.Println(testStore != nil)
	// Output: true
}
