// Package oauth is an OAuth 2.1 authorization server for MCP clients and
// other public clients: authorization code with PKCE, dynamic client
// registration, client ID metadata documents, rotating refresh tokens,
// revocation, and the RFC 8414 and RFC 9728 metadata documents.
//
// It is a set of protocol primitives with storage-backed managers, not an
// account system. The application keeps its own users, login and consent
// page and calls into the [Server] at four points:
//
//  1. [Server.Authorize] validates an authorization request and returns a
//     handle for the consent page.
//  2. [Server.Request] shows what the client asks for; [Server.Decide]
//     records the signed-in user's decision and returns the redirect URL.
//  3. [Server.Handler] serves the token, revocation and registration
//     endpoints and the metadata documents.
//  4. [Server.Authenticate] checks the bearer token of each request to the
//     protected resource and returns the [Grant] with the user and the
//     application's own payload.
//
// # What it enforces
//
//   - PKCE with S256 only, always; the plain method does not exist.
//   - Exact redirect URI matching, with only the port of registered
//     http URIs for 127.0.0.1 and [::1] ignored (RFC 8252; "localhost" is
//     refused unless [WithLocalhostRedirects]). A scheme deny-list (javascript, data, file, ...), https,
//     loopback http or reverse-domain private-use schemes only, and an
//     optional host allow-list ([WithRedirectHosts]). Repeated
//     authorization parameters are refused.
//   - Authorization codes live 60 seconds, work once, and are bound to the
//     client, the redirect URI and the verifier. A replayed code revokes the
//     grant it created, also after the code has expired. A code that expired
//     unused is only refused, however often it is sent.
//   - Refresh tokens rotate; presenting a used one revokes the grant, with no
//     grace period by default. [WithRefreshRepeat] accepts a repeated one
//     again, under conditions, and needs a [RefreshRepeatStore].
//   - Tokens are bound to one resource (RFC 8707) and refused for any other.
//   - Registered clients are public unless [WithConfidentialClients] lets
//     them ask for a secret, which is stored as a digest and rotated with
//     [Server.RotateClientSecret]. Client ID metadata documents are fetched
//     through netpolicy (no private networks, no redirects, bounded size).
//     Static confidential clients exist but are off unless configured.
//   - Clients the application manages ([WithManagedClients],
//     [Server.CreateClient]) are off unless enabled, need no dynamic
//     registration and are never evicted.
//   - Rate limits per client address (IPv6 per /64) and persistent
//     exponential backoff for client secrets ([WithClientAuthPerAddress]).
//
// [WithErrorHook] receives the causes of server_error answers, and
// [WithMetadataUserAgent] names the server to hosts of metadata documents.
//
// # IDs
//
// [WithClientIDs] admits client IDs in the application's own format, also
// those of clients moved over from another server; whether such a client is
// confidential comes from its record. [WithGrantIDs] and [WithTokenIDs] name
// grants and token records.
//
// # Scopes and grants
//
// [Decision.Scopes] grants fewer scopes than were requested ([OnlyScopes]) and
// [Decision.GrantTTL] sets the life of the grant. Clients can be limited to a
// list ([Client.Scopes], [StaticClient.Scopes]). With a store that implements
// [GrantStore] a refresh may narrow the access token, grants may have no end
// date ([NoExpiry]), [Server.FindGrants] and [Server.RevokeGrants] administer
// them, and each records its last use and why it was revoked.
//
// # Transactions
//
// A store that implements [TxStore] can write a change in one SQL
// transaction: [WithTransactor] lets the server open it, also for
// [Server.Handler], with [WithAuditTx] writing the audit entry in it, and
// [Server.DecideTx], [Server.TokenTx], [Server.RevokeTx],
// [Server.RevokeGrantTx], [Server.RevokeGrantsTx] and
// [Server.RotateClientSecretTx], [Server.CreateClientTx],
// [Server.UpdateClientTx] and [Server.DeleteClientTx] write in the caller's.
// Without either, the server writes step by step.
//
// # Tokens and storage
//
// Codes, access tokens, refresh tokens and consent handles have the format
// "<app>_<kind>_<43 base64url characters>" (see package auth/token) and are
// stored only as digests, from unkeyed SHA-256 or a keyed hasher
// ([WithHasher]). The application provides a [Store] over its database;
// [MemoryStore] is for tests, and package oauthtest checks any store against
// the contract.
//
// # Zero values and concurrency
//
// A Server has no useful zero value: create it with [New]. It is immutable
// and safe for concurrent use if its store and hooks are. The zero
// MemoryStore is ready to use and safe for concurrent use.
//
// See the module's guides for setup, the consent page, storage and the
// threat model.
package oauth
