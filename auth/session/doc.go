// Package session provides server-side browser sessions and the HTTP
// protections that go with them.
//
// A [Manager] keeps sessions in a [Store] that the application
// implements over its database ([MemoryStore] is one for tests). A
// session token is 256 random bits sent to the browser in a cookie and
// stored only as a digest ([Hasher]: SHA-256 by default, keyed HMAC with
// versioned keys through [NewHMAC]). Sessions end after an idle timeout
// (30 minutes by default) and an absolute lifetime (12 hours); their last
// use is written at most once a minute.
//
// Main entry points:
//
//   - [Manager.Create] after sign-in, [Manager.Authenticate] per
//     request, [Manager.Validate] to re-check without counting as use.
//   - [Manager.Rotate] whenever privilege changes (such as the second
//     factor of a limited session), [Manager.Revoke], [Manager.RevokeID]
//     ([Manager.RevokeIDReport] says whether it ended anything),
//     [Manager.RevokeUser], [Manager.List] and [Manager.Purge]
//     ([WithRetention] keeps ended sessions for a while).
//   - [Manager.Reauthenticate] records a password or second factor
//     confirmed again without replacing the token or CSRF secret.
//   - [Manager.ValidateID] checks a session by its ID, for things that
//     act for it, such as upload links.
//   - [Manager.RequireRecent] for step-up: a recent primary
//     authentication, optionally a recent second factor. A
//     [Session.Limited] session (second factor pending) never passes.
//   - [Manager.CSRFToken] and [Manager.VerifyCSRF]: tokens derived with
//     HMAC from a per-session secret.
//   - [Cookie] for "__Host-" cookies, [SameOrigin] for the Origin and
//     Sec-Fetch-Site check, [SafeRedirect] for post-sign-in redirects.
//   - [Manager.Middleware], which ties these together for an
//     [net/http.Handler], and [FromContext] for handlers.
//   - [Manager.CreateTx], [Manager.RotateTx] and the other Tx methods
//     work in the caller's SQL transaction ([TxStore], [Querier]);
//     [Manager.ValidateTx] checks a session in it.
//   - [Revocations], [WithRevocations] and [Manager.Watch] tell open
//     streams to check again when a session is revoked.
//   - [Manager.BearerMiddleware] for clients without cookies,
//     [Session.Scope] with [Manager.RevokeScope], and [WithCheck] for
//     rules of your own.
//
// Refused tokens always produce the same unwrapped [ErrUnauthorized];
// the reason goes to the optional audit hook ([WithAudit]). Errors and
// audit events never contain tokens, digests or CSRF secrets.
//
// A Manager is created with [NewManager]; its zero value is not usable.
// It is safe for concurrent use when its store and hooks are. The zero
// [MemoryStore], [Revocations] and [Cookie] are ready to use; Revocations
// is safe for concurrent use and never blocks the code that revokes.
//
// The sessiontest package checks a Store implementation against the
// contract. The module's guides cover setup, step-up and second
// factors, storage, transactions, streams, bearer sessions, and the
// threat model.
package session
