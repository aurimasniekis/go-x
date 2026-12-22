package oauth_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// An application creates, changes and deletes the clients it vetted, without
// opening dynamic registration.
func ExampleServer_CreateClient() {
	ctx := context.Background()
	srv, err := oauth.New(oauth.NewMemoryStore[struct{}](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read", Description: "Read data"}}),
		oauth.WithManagedClients(),
	)
	if err != nil {
		fmt.Println(err)
		return
	}

	in := oauth.ManagedClient{
		Name:         "Reports",
		RedirectURIs: []string{"https://reports.example.com/callback"},
		Scopes:       []string{"read"},
	}
	// Show the secret to the operator now: it cannot be read back.
	client, secret, err := srv.CreateClient(ctx, in, true)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(client.Name, client.Managed, client.Confidential(), secret != "")

	in.Name = "Reports (staging)"
	client, err = srv.UpdateClient(ctx, client.ID, in)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(client.Name)

	managed := true
	clients, err := srv.FindClients(ctx, oauth.ClientFilter{Managed: &managed})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(len(clients))

	// Its grants are revoked with it.
	if err := srv.DeleteClient(ctx, client.ID); err != nil {
		fmt.Println(err)
		return
	}
	_, err = srv.FindClient(ctx, client.ID)
	fmt.Println(err != nil)
	fmt.Println(srv.Metadata().RegistrationEndpoint == "")
	// Output:
	// Reports true true true
	// Reports (staging)
	// 1
	// true
	// true
}
