package approvaltest_test

import (
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/approval/core/approvaltest"
)

// A store of your own is checked from one of its tests.
func Example() {
	test := func(t *testing.T) {
		t.Helper()
		approvaltest.Run(t, func(*testing.T) approval.Store {
			return approval.NewMemoryStore() // your store, empty
		})
	}
	fmt.Println(test != nil)
	// Output: true
}
