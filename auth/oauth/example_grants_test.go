package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// consent registers a client with srv and returns the handle of its pending
// request for the scopes.
func consent(srv *oauth.Server[Project], scope string) (clientID, handle string) {
	ctx := context.Background()
	reg, oerr := srv.Register(ctx, "192.0.2.10", oauth.Registration{RedirectURIs: []string{"https://client.example.org/cb"}})
	if oerr != nil {
		panic(oerr)
	}
	handle, oerr = srv.Authorize(ctx, "192.0.2.10", oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: "https://client.example.org/cb", Scope: scope,
		CodeChallenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", CodeChallengeMethod: "S256",
	})
	if oerr != nil {
		panic(oerr)
	}
	return reg.ClientID, handle
}

func newScopedServer() *oauth.Server[Project] {
	srv, err := oauth.New[Project](oauth.NewMemoryStore[Project](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}),
		oauth.WithDCR(0),
	)
	if err != nil {
		panic(err)
	}
	return srv
}

// The consent page lets the user untick scopes: grant only the ticked ones.
// An empty selection is an error, never "all", and the request stays pending.
func ExampleOnlyScopes() {
	ctx := context.Background()
	srv := newScopedServer()
	_, handle := consent(srv, "read write")

	var ticked []string // the user unticked everything
	_, err := srv.DecideWith(ctx, handle, oauth.Decision[Project]{
		UserID: "user-42", Approve: true, Scopes: oauth.OnlyScopes(ticked...),
	})
	fmt.Println(errors.Is(err, oauth.ErrScopeChoice))

	ticked = []string{"read"}
	res, err := srv.DecideWith(ctx, handle, oauth.Decision[Project]{
		UserID: "user-42", Approve: true, Scopes: oauth.OnlyScopes(ticked...),
		GrantTTL: oauth.NoExpiry, // until revoked
	})
	if err != nil {
		panic(err)
	}
	grants, err := srv.Grants(ctx, "user-42")
	if err != nil {
		panic(err)
	}
	fmt.Println(res.GrantID == grants[0].ID, grants[0].Scopes, grants[0].ExpiresAt.IsZero())
	// Output:
	// true
	// true [read] true
}

// An administration page pages through grants, newest first.
func ExampleServer_FindGrants() {
	ctx := context.Background()
	srv := newScopedServer()
	for _, user := range []string{"alice", "bob", "alice"} {
		_, handle := consent(srv, "read")
		if _, err := srv.Decide(ctx, handle, user, true, Project{}); err != nil {
			panic(err)
		}
	}

	f := oauth.GrantFilter{UserID: "alice", ActiveAt: time.Now(), Limit: 1}
	for {
		page, err := srv.FindGrants(ctx, f)
		if err != nil {
			panic(err)
		}
		if len(page) == 0 {
			break
		}
		for _, g := range page {
			fmt.Println(g.UserID, g.Scopes)
		}
		last := page[len(page)-1]
		f.Before = oauth.Cursor{At: last.CreatedAt, ID: last.ID}
	}
	// Output:
	// alice [read]
	// alice [read]
}

// Closing an account revokes every grant of the user, whatever the client,
// and records why.
func ExampleServer_RevokeGrants() {
	ctx := context.Background()
	srv := newScopedServer()
	clientID, handle := consent(srv, "read")
	redirect, err := srv.Decide(ctx, handle, "alice", true, Project{})
	if err != nil {
		panic(err)
	}
	u, _ := url.Parse(redirect)
	fmt.Println(u.Query().Has("code"))

	n, err := srv.RevokeGrants(ctx, oauth.GrantSelector{UserID: "alice"}, "account_closed")
	if err != nil {
		panic(err)
	}
	grants, err := srv.FindGrants(ctx, oauth.GrantFilter{ClientID: clientID})
	if err != nil {
		panic(err)
	}
	fmt.Println(n, grants[0].RevokeReason)

	// An empty selector never means everything.
	_, err = srv.RevokeGrants(ctx, oauth.GrantSelector{}, "oops")
	fmt.Println(errors.Is(err, oauth.ErrInvalidOption))
	// Output:
	// true
	// 1 account_closed
	// true
}
