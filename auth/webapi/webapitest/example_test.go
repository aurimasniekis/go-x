package webapitest_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

// Run checks a UserStore implementation. Give it a function that returns a
// fresh, empty store; here the in-memory one passes its own suite. In a
// test file this is the whole test.
func ExampleRun() {
	// In a _test.go file of the service:
	//
	//     func TestUserStore(t *testing.T) {
	//         webapitest.Run(t, func(t *testing.T) webapitest.Seeder { return newMyStore(t) })
	//     }
	fmt.Println("conformance suite")
	// Output: conformance suite
}

// RunIdentities checks the optional webapi.IdentityLinker part of a store.
func ExampleRunIdentities() {
	// In a _test.go file of the service:
	//
	//     func TestIdentityLinker(t *testing.T) {
	//         webapitest.RunIdentities(t, func(t *testing.T) webapitest.IdentitySeeder { return newMyStore(t) })
	//     }
	fmt.Println("identity conformance suite")
	// Output: identity conformance suite
}

// MemoryStore holds users for tests of a service that mounts webapi.
func ExampleMemoryStore() {
	store := &webapitest.MemoryStore{}
	store.Add(webapi.User{ID: "u1", Username: "alice"})
	u, err := store.UserByUsername(context.Background(), "alice")
	fmt.Println(u.ID, err)
	// Output: u1 <nil>
}
