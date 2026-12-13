package oidc_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
)

// A whole login against the in-process test provider. In an application the
// provider is a real one (Provider.Issuer), the NetPolicy option is left
// out, and the two halves run in separate HTTP handlers: Start in the
// handler that begins sign-in, Callback in the redirect URI handler.
func Example() {
	tb := &exampleTB{}
	defer tb.Close()
	ctx := context.Background()
	idp := oidctest.New(tb)
	client := oidc.NewClient(oidc.NewMemoryStore(),
		oidc.WithRedirectURI("https://app.example/callback"),
		oidc.WithNetPolicy(idp.NetPolicy()), // tests only: allow loopback and http
	)
	provider := idp.Provider("corp") // ID, Issuer, ClientID, ClientSecret

	// 1. Start: redirect the browser to start.RedirectURL and set
	// start.Binding as an HttpOnly cookie.
	start, err := client.Start(ctx, provider, oidc.StartInput{Purpose: "login", ReturnTo: "/dashboard"})
	if err != nil {
		fmt.Println(err)
		return
	}

	// The browser signs in at the provider and comes back with state and
	// code (idp.Follow plays that part).
	in := idp.Follow(ctx, start)

	// 2. Callback: pass the query parameters and the binding cookie.
	res, err := client.Callback(ctx, provider, in)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(res.Claims.Subject, res.Claims.Email, res.Purpose, res.ReturnTo)

	// A second use of the same state is refused.
	_, err = client.Callback(ctx, provider, in)
	fmt.Println(errors.Is(err, oidc.ErrInvalidState))
	// Output:
	// user-1 user@example.com login /dashboard
	// true
}

// JITRules decides whether a user may be created on first sign-in.
func ExampleJITRules_Allow() {
	rules := oidc.JITRules{
		EmailDomains:         []string{"example.com"},
		Groups:               []string{"staff"},
		RequireVerifiedEmail: true,
	}
	ok, _ := rules.Allow(oidc.Claims{Email: "ada@example.com", EmailVerified: true, Groups: []string{"staff"}})
	fmt.Println(ok)
	ok, reason := rules.Allow(oidc.Claims{Email: "eve@evil.example", EmailVerified: true, Groups: []string{"staff"}})
	fmt.Println(ok, reason)
	// Output:
	// true
	// false email_domain
}

// Pin a multi-tenant Microsoft Entra or Google Workspace provider to your
// own tenant or domain, and read a claim the package does not model.
func ExampleClaims_Extra() {
	c := oidc.Claims{
		Tenant:       "tenant-1",
		HostedDomain: "example.com",
		Raw:          []byte(`{"tid":"tenant-1","hd":"example.com","roles":["admin"]}`),
	}
	rules := oidc.JITRules{Tenants: []string{"tenant-1"}, HostedDomains: []string{"example.com"}}
	ok, _ := rules.Allow(c)
	fmt.Println(ok)

	var roles []string
	if err := c.Extra("roles", &roles); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(roles)
	fmt.Println(errors.Is(c.Extra("missing", &roles), oidc.ErrClaimNotFound))
	// Output:
	// true
	// [admin]
	// true
}

// SanitizeReturnTo keeps only local paths, so a stored return address
// cannot become an open redirect.
func ExampleSanitizeReturnTo() {
	fmt.Println(oidc.SanitizeReturnTo("/settings?tab=security"))
	fmt.Println(oidc.SanitizeReturnTo("//evil.example/x"))
	fmt.Println(oidc.SanitizeReturnTo("https://evil.example"))
	// Output:
	// /settings?tab=security
	// /
	// /
}

// A Provider never prints its client secret.
func ExampleProvider_String() {
	p := oidc.Provider{ID: "corp", Issuer: "https://idp.example", ClientID: "app", ClientSecret: "s3cret"}
	fmt.Println(p)
	// Output: oidc.Provider{ID: "corp", Issuer: "https://idp.example", ClientID: "app"}
}

// The in-process provider can sign tokens a client must refuse.
func ExampleClient_Callback_rejection() {
	tb := &exampleTB{}
	defer tb.Close()
	ctx := context.Background()
	idp := oidctest.New(tb)
	client := oidc.NewClient(oidc.NewMemoryStore(),
		oidc.WithRedirectURI("https://app.example/callback"), oidc.WithNetPolicy(idp.NetPolicy()))
	provider := idp.Provider("corp")

	idp.SetSigningAlg("none") // an unsigned token
	start, err := client.Start(ctx, provider, oidc.StartInput{})
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = client.Callback(ctx, provider, idp.Follow(ctx, start))
	fmt.Println(errors.Is(err, oidc.ErrTokenValidation))
	// Output: true
}

// Build the RP-initiated logout redirect for a provider that advertises an
// end session endpoint.
func ExampleClient_LogoutURL() {
	tb := &exampleTB{}
	defer tb.Close()
	ctx := context.Background()
	idp := oidctest.New(tb)
	client := oidc.NewClient(oidc.NewMemoryStore(), oidc.WithNetPolicy(idp.NetPolicy()))
	provider := idp.Provider("corp")

	u, err := client.LogoutURL(ctx, provider, "id-token-hint", "https://app.example/bye")
	if err != nil {
		fmt.Println(err)
		return
	}
	pu, err := url.Parse(u)
	if err != nil {
		fmt.Println(err)
		return
	}
	q := pu.Query()
	fmt.Println(pu.Path, q.Get("id_token_hint"), q.Get("post_logout_redirect_uri"))
	// Output: /logout id-token-hint https://app.example/bye
}

// A MemoryStore is bounded; call Purge from a periodic job to free the slots
// of flows that expired without a callback.
func ExampleMemoryStore_Purge() {
	store := oidc.NewMemoryStore(oidc.WithMemoryStoreLimit(100))
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	_ = store.Put(context.Background(), oidc.FlowState{
		StateDigest: []byte("abandoned"),
		StartedAt:   start,
		ExpiresAt:   start.Add(5 * time.Minute),
	})
	fmt.Println(store.Purge(start.Add(10*time.Minute)), store.Len())
	// Output: 1 0
}

// exampleTB lets examples, which have no *testing.T, start an oidctest.IDP.
type exampleTB struct{ cleanups []func() }

func (e *exampleTB) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }
func (e *exampleTB) Cleanup(f func())                  { e.cleanups = append(e.cleanups, f) }
func (e *exampleTB) Close() {
	for _, f := range slices.Backward(e.cleanups) {
		f()
	}
}
