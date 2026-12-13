// Package oidctest helps test code that uses the oidc package. It has two
// parts.
//
// [IDP] is an in-process OpenID Connect provider on a loopback test server,
// with discovery, a key set, an authorization endpoint that redirects at
// once, a token endpoint that checks PKCE and the client secret, key
// rotation and knobs that produce malformed tokens. Because it listens on
// loopback and plain http, tests build the client with
// [IDP.NetPolicy]:
//
//	idp := oidctest.New(t)
//	c := oidc.NewClient(oidc.NewMemoryStore(),
//		oidc.WithRedirectURI("https://app.example/callback"),
//		oidc.WithNetPolicy(idp.NetPolicy()))
//
// [RunStateStore] checks an [oidc.StateStore] implementation against its
// contract.
//
// [New] takes the small [TB] interface, which every [testing.TB]
// satisfies, so an IDP also works in fuzz tests and examples.
//
// An IDP is safe for concurrent use. Nothing here is for production.
package oidctest
