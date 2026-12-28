// Package webapi is a JSON sign-in API for single-page apps, mounted on a
// net/http mux. It puts the go-x authentication modules behind endpoints a
// browser app calls with fetch: password sign-in, TOTP and recovery codes,
// OpenID Connect sign-in, sessions, step-up reauthentication and API tokens.
//
// # What the service provides
//
// The service owns its users. It implements [UserStore] over its database
// and builds the collaborators it already has: an auth/session Manager, an
// auth/rbac Engine, optionally an auth/token Manager (with [TokenScope]), an
// auth/oidc Client and an audit Recorder. [Config] carries the required ones
// and [Option]s the rest. [New] checks them; [API.Mount] or [API.Handler]
// serves the endpoints (see the README for the table).
//
// # Middleware chains
//
// [API.Browser] guards routes the SPA calls with the session cookie: it
// refuses unsafe requests that are not provably same-origin, refuses unsafe
// requests with a session and no valid CSRF token, authenticates the session
// and puts a [Principal] on the context. [API.Bearer] guards routes API
// clients call with an API token: no cookies, no origin or CSRF checks. Both
// yield the same [Principal] type, with permissions, which [PrincipalFrom]
// returns. [API.RequireAuth], [API.RequirePermission] and
// [API.RequireRecent] are the guards to put behind them; the last is the
// step-up guard that answers 401 reauth_required or mfa_required so the SPA
// can show a modal, call POST /reauth and retry.
//
// [API.Authenticate] is both chains in one, for routes that pages and API
// clients share. All three set the audit actor and request metadata on the
// context. [API.EndWithSession] ends a long-lived response when its session
// or token stops being valid.
//
// # Description
//
// [API.OpenAPI] returns an OpenAPI 3.1 document of the mounted endpoints,
// from the same table as the handler. The request and response bodies are
// exported types.
//
// # Security properties
//
// Every unsafe request is same-origin checked; every unsafe request with a
// session needs its CSRF token. Passwords, TOTP and recovery codes are
// throttled with ratelimit.Backoff per account and per network (429 with
// Retry-After). TOTP steps and recovery codes are redeemed by compare-and-swap
// in the [UserStore], so replays and races fail. TOTP secrets pass through a
// [Sealer] when one is configured; recovery codes are stored as keyed
// digests. A password reset, two-factor reset, disable or delete that happens
// while a sign-in, a session change or a token issue is in progress takes the
// new session or token back, and an identity link back, provided the service
// commits the change before it ends the sessions (see [UserStore] and the guide
// on changes during a sign-in). A [UserStore] that calls the [ChangeCheck] in
// the context of its writes confirms the session and the account inside the
// transaction that stores a change, and so does the store of the API tokens
// for the ones a user issues and revokes. Writes of the service's own can confirm
// the session or token of a request the same way, with the [CallerCheck] in its
// context.
//
// With [WithStrictAudit] a request fails when the audit event of its success
// cannot be stored: a store that calls the [ChangeRecord] in the context of its
// writes stores the event with the change, and a session or API token is
// recorded before the client gets it. Ending sessions never waits for the audit
// log.
//
// Sessions are rotated when privilege changes and any session the browser
// presents at sign-in is revoked once the sign-in succeeds. SSO identities are matched by
// (issuer, subject), never by e-mail; accounts are created on first SSO
// sign-in only with [WithJIT]. Redirect targets are checked local paths.
// Raw API tokens, recovery codes and TOTP secrets appear in one response
// each and never in logs, audit events or lists. Errors are RFC 9457
// problem+json through apperr.
//
// # Concurrency and zero values
//
// An [API] is safe for concurrent use when its collaborators are; its zero
// value is not usable, create it with [New]. A [Config] is plain data.
package webapi
