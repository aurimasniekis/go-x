package oauth_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// An application keeps its own client ID format, for the clients it moved over
// from another server and for new ones.
func ExampleWithClientIDs() {
	var n int
	srv, err := oauth.New(oauth.NewMemoryStore[struct{}](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithManagedClients(),
		oauth.WithClientIDs(
			func(id string) bool { return strings.HasPrefix(id, "app_") },
			// Use something unique in production, such as a ULID.
			func() (string, error) { n++; return fmt.Sprintf("app_%d", n), nil },
		),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	client, _, err := srv.CreateClient(context.Background(), oauth.ManagedClient{
		Name:         "Reports",
		RedirectURIs: []string{"https://reports.example.com/callback"},
	}, true)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(client.ID, client.Confidential())
	// Output: app_1 true
}
