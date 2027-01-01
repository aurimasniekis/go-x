package catest_test

import (
	"context"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// Test code that issues certificates against somebody else's CA, signed by a
// fake remote signer.
func Example() {
	ctx := context.Background()
	signer, err := catest.NewSigner(time.Now())
	if err != nil {
		fmt.Println(err)
		return
	}
	m, err := ca.New(ca.NewMemory(), catest.NewSealer())
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := m.Adopt(ctx, "test", signer.External()); err != nil {
		fmt.Println(err)
		return
	}
	_, err = m.Certificate(ctx, "test", "a.test")
	fmt.Println(err, signer.Calls())
	// Output: <nil> 1
}
