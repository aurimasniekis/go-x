// Package oauthclient manages connected third-party OAuth 2.0 accounts, one
// per owner: an application holds a user's access and refresh tokens for an
// external API. It is the client side; for an authorization server see the
// auth/oauth module, and for sign-in with OpenID Connect see auth/oidc.
//
// A [Manager], built by [New] from an oauth2.Config, a [Store] and a
// [Sealer], does it all:
//
//   - [Manager.Connect] and [Manager.Callback] run the authorization code
//     flow with PKCE and single-use state;
//   - [Manager.Token], [Manager.Client] and [Manager.TokenSource] give a
//     valid access token, refreshing before expiry with one request however
//     many callers there are;
//   - a rotated refresh token is stored before the new access token is used;
//   - a refused refresh token (invalid_grant) puts the account in
//     [StateReauthRequired], and no refresh is tried again until the user
//     connects anew; other failures are retried with backoff;
//   - [Manager.Disconnect] deletes the account and revokes the token.
//
// Tokens and PKCE verifiers are sealed before they reach the store, normally
// with a keyring.Sealer. [NewMemoryStore] is for tests, [NewSQLiteStore]
// keeps accounts in SQLite (see [Install]).
//
// A Manager, MemoryStore and SQLiteStore are safe for concurrent use; their
// zero values are not usable. Refreshing is single-flight within one Manager.
package oauthclient
