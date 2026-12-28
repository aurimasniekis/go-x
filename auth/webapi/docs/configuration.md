---
title: Configuration
weight: 10
summary: Every Config field and option, its default, and what to set in production.
---


`webapi.New(Config, ...Option)` returns an error wrapping
`webapi.ErrInvalidOption` for a missing collaborator or a bad option.

## Config

| Field | Required | Meaning |
| ----- | -------- | ------- |
| `PublicURL` | yes | The origin the SPA is served from, without a path. Unsafe requests must come from it; cookies are `Secure` when it is https. |
| `Users` | yes | The service's `UserStore`. |
| `Sessions` | yes | `*session.Manager`. Its reauthentication window sets how long a sign-in counts as recent. |
| `RBAC`, `Domain` | yes | The engine and the domain whose roles and permissions are reported and capped. |
| `RecoveryKey` | yes | 32+ bytes keying the recovery code digests and the public identity IDs. Keep it stable: changing it invalidates every stored recovery code and changes every identity ID. |
| `Hasher` | no | `*password.Hasher`; default is the library's Argon2id defaults. |
| `Tokens` | no | `*token.Manager[webapi.TokenScope]`; without it the token endpoints are not mounted and `Bearer` refuses every token. |

## Options

| Option | Default |
| ------ | ------- |
| `WithPrefix` | `/auth` |
| `WithCookie` | name `session`, `Secure` and `__Host-` when `PublicURL` is https |
| `WithLogger` | silent |
| `WithRecorder` | no audit events |
| `WithStrictAudit` | off: a failure to store an audit event is only logged |
| `WithThrottle` | in-memory `ratelimit.Backoff` (forgets on restart, per process): give a persistent one |
| `WithClock` | `time.Now` |
| `WithTOTP` | 6 digits, 30 s, one step of drift |
| `WithIssuer` | host of `PublicURL` |
| `WithSealer` | none: TOTP secrets are stored as given. Set one (`keyring`'s `Sealer` fits) |
| `WithClientIP` | `RemoteAddr`. Behind a proxy, pass the address your trusted proxy layer resolved |
| `WithProblemWriter` | writer with `webapi.Status`; a custom one must map this package's codes |
| `WithLoopbackAlias` | off (development: lets `localhost` and `127.0.0.1` pages pass the origin check) |
| `WithOIDC` | no SSO |
| `WithJIT` | off: an SSO identity with no linked user is refused |
| `WithSSOPaths` | success `/`, failure `/login` |
| `WithSSOLinkPaths`, `WithSSOReauthPaths` | the paths of `WithSSOPaths` |
| `WithSSOFlowParam` | off: no `sso_flow` in failure redirects |
| `WithSSOStartLimit` | 1 start per 2 s per network, burst 10 |
| `WithSSOSecondFactor` | off: SSO skips the local TOTP |
| `WithTokenTTL` | 30 days default, 365 days longest |

## Strict audit

`WithStrictAudit` makes a request fail when the audit event of its success
cannot be stored, instead of logging that. It needs `WithRecorder`. Changes of
accounts need a user store that supports `ChangeRecord`, and a sink that
implements `audit.TxSink` in the same database; without such a store they are
recorded afterwards as before. Read
[audit events stored with the change](account-changes.md) before you turn it
on: a broken audit log then stops sign-ins and account changes.

## SSO setup

Every flow sends its own provider's callback as the redirect URI:
`<PublicURL><prefix>/sso/<provider id>/callback`. Register exactly that URI at
each identity provider; the `oidc.Client` needs no `oidc.WithRedirectURI`
(one set there is overridden). With `WithLoopbackAlias(true)` and a loopback
`PublicURL`, a flow started on another loopback host keeps that host. Provider IDs are URL segments: `[a-z0-9][a-z0-9_-]{0,31}`. A
provider that vouches for the user also vouches for any second factor it asks
for: the local TOTP applies to password sign-ins only, unless you set
`WithSSOSecondFactor(true)`. To make an SSO user's
step-up work without a password, the SPA sends them to
`/sso/<id>/start?reauth=1`.

## Paths of the SSO flows

`WithSSOPaths` sets where every flow lands. A signed-in user whose link or
reauthentication fails should not land on the sign-in page, so give those
flows paths of their own with `WithSSOLinkPaths` and `WithSSOReauthPaths`;
an empty path keeps the general one. To keep one failure path, add
`WithSSOFlowParam(true)`: failure redirects then carry
`sso_flow=login|link|reauth` next to `sso_error`. A refused callback finds
its flow through a short-lived marker cookie set at the start. The session of
an SSO sign-in stores the provider ID (`provider`), and `GET /sessions` adds
its label (`provider_label`).

## Failed callbacks

The callback is a browser navigation. While single sign-on is configured, what
goes wrong in it sends the browser to the failure path of the flow with
`sso_error`, not to a problem document. The one exception comes before the
callback: the middleware that authenticates a session the browser presents
answers problem JSON when it cannot read the session or the user, as on every
route. The audit event is a
`login`, `session.reauth` or `identity.link` that did not succeed. Its
reason is one of these:

| Reason | What happened | `sso_error` |
| ------ | ------------- | ----------- |
| `sso_refused` | the callback or the provider's answer was refused before there were claims | `failed`, `denied` or `unavailable` (the provider can't be reached) |
| `sso_unknown_provider` | the provider in the path is not configured, for example it was removed during a sign-in; the value from the URL is not recorded | `failed` |
| `sso_unknown_identity`, `sso_jit_…`, `sso_not_allowed` | no account that may sign in with the identity, and none may be created | `not_allowed` |
| `sso_session_mismatch`, `session_mismatch` | a reauthentication or link flow of another session | `failed` |
| `sso_identity_mismatch` | a reauthentication with an identity that is not the user's | `failed` |
| `account_changed`, `session_ended` | see [changes during a sign-in](account-changes.md) | `failed` |
| `linked_elsewhere` | the identity belongs to another user | `linked_elsewhere` |
| `internal_error` | an error of the service, such as a store that can't be reached | `failed` |

The error behind `internal_error` is in neither the audit event nor the URL.
It is logged by the logger of `WithProblemWriter`, or of `WithLogger`: at
`ERROR`, a canceled request at `DEBUG` and a deadline at `WARN`.

A sign-in (`login`) refused or failed after the provider's claims were
verified has the `issuer` and the `subject` in its audit details, so that an
administrator can find the account of somebody who was refused. The audit
trail therefore stores the subject: give it the protection and retention that
identifiers of people need.

A start (`GET /sso/{provider}/start`) that cannot reach the provider records a
failed `login` or `session.reauth` with the reason `sso_unavailable`. A start
refused for a missing client address (see `WithClientIP`) redirects with
`sso_error=unavailable` too, but is only logged: that refusal comes before the
rate limit, so anyone could add an audit entry with each request.

## Linking SSO identities to existing accounts

A user store that also implements `IdentityLinker` (`LinkIdentity`,
`UnlinkIdentity`, `Identities`) turns on `POST /sso/{provider}/link`,
`GET /identities` and `DELETE /identities/{id}`. The link flow uses the same
redirect URI as sign-in (the provider's own callback), so identity providers need no new registration. The
identities stay in the service's own tables. The start is a POST with the CSRF
token that returns `{"url"}` for the SPA to navigate to, and it asks the
provider to authenticate the user again. Finishing a link needs the second
factor when the account has it on (see
[changes during a sign-in](account-changes.md)). Check the store with
`webapitest.RunIdentities`. The browser lands on `next` (a local path) or the
success path of `WithSSOLinkPaths` (`WithSSOPaths` without it); a failure goes to the failure path with
`sso_error=failed` or `sso_error=linked_elsewhere`. `next` comes from the query or the optional JSON body `{"next": ...}` (the query wins). A start that fails (rate limited, provider unavailable) is a JSON answer, `429`/`503` problem+json, because the SPA calls it with `fetch`. Unlinking is refused when it
would leave the account without a password or another identity. The API checks
it for the early answer and the store enforces it atomically:
`UnlinkIdentity` returns `ErrLastSignInMethod` when the user has no password
and it is their only identity, so concurrent unlinks cannot both pass.
An SQL store gets this by locking the user row (`SELECT … FOR UPDATE`) before
counting and deleting, or by running the transaction as `SERIALIZABLE` with a
retry; a single conditional `DELETE` under `READ COMMITTED` is not enough
(shown on PostgreSQL). `webapitest.RunIdentities` covers the race. After a
successful unlink the API ends the user's other sessions that signed in
through the same issuer (a session records the issuer, not the subject; the
current session stays). An SSO sign-in records the issuer in the session's
`Data` under `webapi.oidc_issuer`, so renaming or removing a provider changes
nothing. Sessions from versions that did not record it hold a provider ID or
an issuer URL: unlinking also ends those whose provider ID is not configured
any more, whichever identity they came from, because the issuer behind it
cannot be known. One case cannot be detected: such a session whose provider ID
now points at another issuer is judged by the new one, so give a different
issuer a new ID. A session store must keep `Data`. Identity IDs in responses and audit
targets are an HMAC under `Config.RecoveryKey`, so they do not reveal the
subject.

## Roles of new SSO users

`CreateFederated` must give the new user a role in the same transaction as
the account: the API reloads the RBAC engine right after it, and a user
without a grant has no permissions.
