package credentialtest_test

import (
	"context"
	"fmt"
	"net/http"

	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/credential/core/credentialtest"
)

// A fake provider shows that a refused token is replaced once.
func Example() {
	provider := credentialtest.New("first-token", "second-token")
	broker, err := credential.New([]credential.Binding{{
		Ref: "api", Hosts: []string{"api.example.com"}, Scheme: credential.Bearer, Provider: provider,
	}})
	if err != nil {
		panic(err)
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusOK} {
		req, err := http.NewRequestWithContext(
			context.Background(), http.MethodGet, "https://api.example.com/", nil)
		if err != nil {
			panic(err)
		}
		done, err := broker.Attach(req.Context(), "", "api", req)
		if err != nil {
			panic(err)
		}
		done(status) // what the upstream answered
	}
	fmt.Println(provider.Calls(), provider.Refreshes())
	// Output: 2 1
}
