# auth/webapi

JSON sign-in API for single-page apps, mounted on a `net/http` mux: password
sign-in, TOTP two-factor with single-use recovery codes, OpenID Connect
sign-in, sessions, step-up reauthentication and API tokens, built on
[auth/session](../session/README.md), [auth/password](../password/README.md),
[auth/otp](../otp/README.md), [auth/token](../token/README.md),
[auth/oidc](../oidc/README.md), [auth/rbac](../rbac/README.md),
[ratelimit](../../ratelimit/README.md) and [audit](../../audit/README.md).
Errors are RFC 9457 problem+json through [apperr](../../apperr/README.md).

It is the JSON counterpart of the server-rendered flows in
[examples/authwebapp](../../examples/authwebapp/README.md): the same
protections, as endpoints a React (or any) SPA calls with `fetch`.

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/webapi
```

## Mount it

The service implements [`UserStore`](#the-userstore-contract) over its
database and passes the collaborators it already has:

```go
api, err := webapi.New(webapi.Config{
    PublicURL:   "https://app.example.com", // origin of the SPA
    Users:       users,                      // your webapi.UserStore
    Sessions:    sessions,                   // *session.Manager
    RBAC:        engine,                     // *rbac.Engine
    Domain:      "app",                      // RBAC domain of your users
    RecoveryKey: recoveryKey,                // 32+ bytes of a persistent secret
    Tokens:      tokens,                     // *token.Manager[webapi.TokenScope], optional
},
    webapi.WithSealer(keys.Sealer("totp")), // seal TOTP secrets (keyring fits)
    webapi.WithRecorder(recorder),          // audit events
    webapi.WithThrottle(backoff),           // persistent ratelimit.Backoff
    webapi.WithClientIP(resolvedIP),        // the address your proxy layer resolved
    webapi.WithOIDC(oidcClient, webapi.SSOProvider{Provider: provider, Label: "Company SSO"}),
    webapi.WithJIT(oidc.JITRules{EmailDomains: []string{"example.com"}}),
)
mux := http.NewServeMux()
api.Mount(mux) // /auth/...
```

Without options the API is already safe by default: an in-memory throttle,
no SSO, no account creation from SSO, no audit sink. TOTP secrets are stored
as given unless you set a `Sealer`: always do in production. See the
[configuration guide](docs/configuration.md).

## Endpoints

All paths are under the prefix (default `/auth`). Bodies are JSON
(`Content-Type: application/json`); errors are `application/problem+json`.
"CSRF" means the request needs the `X-CSRF-Token` header and a same-origin
`Origin`; every unsafe (non-GET) endpoint is same-origin checked, with or
without a session.

| Endpoint | Needs | Does |
| -------- | ----- | ---- |
| `GET /me` | nothing | The signed-in user (`id`, `username`, `name`), `roles`, `permissions`, `two_factor_enabled`, `has_password`, `limited` (2FA pending), `csrf_token`, the SSO `providers` and `identities` (how many SSO identities are linked; 0 without an `IdentityLinker` store). With no session: `authenticated: false`, which is what the sign-in page needs. |
| `POST /login` `{username, password}` | same-origin | 200 with the session document; `mfa_required: true` and `limited: true` when TOTP is on (a limited session may only do `/login/2fa`, `/reauth`, `/logout`). Wrong credentials: 401 `invalid_credentials`. Throttled: 429 `rate_limited` with `Retry-After`. |
| `POST /login/2fa` `{code}` or `{recovery_code}` | limited session, CSRF | Completes sign-in (session rotated, `limited: false`). 401 `invalid_code` when wrong, replayed or used. |
| `POST /logout` | CSRF | 204; revokes the session and clears the cookie. Also 204 without a session or for one that has ended. If the session store fails to revoke it: 500 `internal_error` (a timeout or cancellation keeps its own code), the cookie stays and the request can be repeated; a client that ignores the answer stays signed in. |
| `POST /logout/others` | session, CSRF | Revokes every other session of the user: `{revoked: n}`. |
| `POST /reauth` `{password}` and/or `{code}` / `{recovery_code}` | session (limited too), CSRF | Step-up: the password refreshes the sign-in time, a code the second factor. Rotates the session; returns the session document. |
| `POST /password` `{current_password, new_password}` | step-up, CSRF | Changes the password, ends all other sessions, rotates this one; if that fails once the password is stored, ends all sessions. SSO-only accounts omit `current_password`. |
| `POST /2fa/enroll` | step-up, CSRF | New pending secret: `{secret, otpauth_uri}`, shown once. Calling it again replaces the pending secret. |
| `POST /2fa/confirm` `{code}` | step-up, CSRF | Turns TOTP on; `{recovery_codes: [...], me}`, codes shown once. |
| `POST /2fa/disable` | step-up with second factor, CSRF | 204; removes the secret and the recovery codes. The user's other sessions stay, on purpose: the request needs a recent second factor and locks the user out of nothing. `POST /logout/others` ends them. |
| `POST /2fa/recovery-codes` | step-up with second factor, CSRF | Replaces all recovery codes: `{recovery_codes: [...]}`, shown once. |
| `GET /sessions` | session | The user's sessions (`id`, `current`, `method`, `provider`, `provider_label`, `created_at`, `last_seen_at`, `ip`, `user_agent`, ...). For SSO sessions `provider` is the provider ID (as in `GET /me`) and `provider_label` its button text; sessions created by earlier versions stored the issuer URL, which is mapped to the configured provider with that issuer. |
| `DELETE /sessions/{id}` | session, CSRF | Revokes one of the user's own sessions; 404 for anyone else's. |
| `POST /tokens` `{name, permissions?, expires_in?}` | step-up, CSRF | Issues an API token: `{token, id, name, hint, permissions, expires_at}`; `token` is shown once. Permissions are capped by the owner's (`rbac.Cap`); asking for none the owner holds is 403. |
| `GET /tokens` | session | The user's tokens, without raw values. |
| `DELETE /tokens/{id}` | session, CSRF | Revokes a token; 404 for anyone else's. |
| `GET /sso/{provider}/start?next=&reauth=1` | nothing (`reauth`: session) | 303 to the provider. `next` is a local path; anything else is ignored. Rate limited per network: over the limit it redirects with `sso_error=rate_limited`. A start that cannot reach the provider redirects with `sso_error=unavailable` and is audited. A failed `reauth=1` flow goes to the reauth failure path (`WithSSOReauthPaths`). `reauth=1` reauthenticates an account that has no password. |
| `GET /sso/{provider}/callback` | binding cookie | 303 back into the SPA: to `next` or the success path; on error to the failure path with `?sso_error=failed\|denied\|unavailable\|not_allowed\|linked_elsewhere`, also for errors of the service itself (`failed`, audited with the reason `internal_error`) and for a provider that is not configured; 404 only without single sign-on. Refused and failed sign-ins store the provider's subject in the audit trail (see [failed callbacks](docs/configuration.md)). It also completes link flows. This is the redirect URI to register at each identity provider: `<PublicURL><prefix>/sso/<id>/callback`, one per provider. The API sends it with every flow, so the `oidc.Client` needs no `oidc.WithRedirectURI`. |
| `POST /sso/{provider}/link?next=` | step-up, CSRF | Optional JSON body `{"next": "/path"}`; `next` in the query wins when both are given, and either is validated as a local path. A start that cannot happen (rate limited, provider down) answers `application/problem+json`, not a redirect: 429 `rate_limited` with `Retry-After`, 503 `unavailable`. Starts linking a provider identity to the signed-in user and answers `{url}`, the provider's authorization URL, which the SPA navigates to. It is a POST with the CSRF token so another site cannot start a flow for the user, and the flow makes the provider authenticate the user again (`prompt=login`, `max_age=0`). The callback (the same redirect URI) links it, then goes to `next` or the success path (`WithSSOLinkPaths`; a failure goes to its failure path). The flow is bound to the user and the session. Finishing a link needs the second factor when the account has it on. Linking is by (issuer, subject) only, never by e-mail; an identity owned by another user ends in `sso_error=linked_elsewhere`, changing nothing. Needs a store that implements `IdentityLinker`. |
| `GET /identities` | session | The user's linked identities: `{identities: [{id, issuer, provider, label, linked_at}]}`. Needs `IdentityLinker`. |
| `DELETE /identities/{id}` | step-up, CSRF | 204; unlinks the identity and ends the user's other sessions that signed in through its issuer, also after the provider was renamed or removed ([details](docs/configuration.md)). 409 `conflict` when it is the last way to sign in (no password and no other identity); 404 for anyone else's. Needs `IdentityLinker`. |

"Step-up" endpoints answer 401 `reauth_required` when the last password
sign-in is older than the session manager's reauthentication window (5 minutes
by default), and 401 `mfa_required` when they need a recent second factor and
the user's last one is older (or the session is limited). The SPA shows a
modal, calls `POST /reauth`, and retries the request. The same guard is
available to the service's own routes as `api.RequireRecent(needMFA)`.

### Problem codes

| Status | `code` | Meaning |
| ------ | -------- | ------- |
| 401 | `unauthenticated` | No or expired session or token: show the sign-in page. |
| 401 | `invalid_credentials` | Wrong username or password. |
| 401 | `invalid_code` | Wrong, replayed or used TOTP or recovery code. |
| 401 | `reauth_required` | Needs a recent password sign-in: `POST /reauth {password}`. |
| 401 | `mfa_required` | A second factor is pending or needs refreshing: `POST /login/2fa` or `POST /reauth {code}`. |
| 403 | `csrf_failed` | Cross-origin request or missing/wrong CSRF token: fetch `/me` and retry. |
| 403 | `forbidden` | Known user without the permission. |
| 422 | `validation_failed` | Invalid body; `errors` lists the fields. |
| 429 | `rate_limited` | Throttled; `Retry-After` says for how many seconds. |

## Middleware for your own routes

```go
// SPA routes: session cookie, same-origin, CSRF.
mux.Handle("GET /api/notes", api.Browser()(api.RequirePermission(readNotes)(notes)))
// Sensitive: needs a sign-in within the reauthentication window.
mux.Handle("POST /api/export", api.Browser()(api.RequireRecent(false)(export)))
// Clients with an API token: no cookies, no CSRF.
mux.Handle("GET /v1/notes", api.Bearer()(api.RequirePermission(readNotes)(notes)))
// Both: a Bearer token, else the session cookie.
mux.Handle("GET /v2/notes", api.Authenticate()(api.RequirePermission(readNotes)(notes)))
// An event stream that closes when the sign-in ends.
mux.Handle("GET /events", api.Browser()(api.RequireAuth(api.EndWithSession()(events))))

func notes(w http.ResponseWriter, r *http.Request) {
    p, _ := webapi.PrincipalFrom(r.Context()) // same type on both chains
    _ = p.UserID; _ = p.Permissions; _ = p.FromToken()
}
```

A token principal holds the token's scope capped by what its owner holds *now*,
so demoting a user demotes their tokens. Use one chain per route (`Authenticate`
where both kinds of caller come), and do not wrap [`Handler`](api.go) in `Browser`: it already has it.

A write of your own can confirm, inside its transaction, that the session or
token of the request still works: call the check that
`CallerCheckFrom(ctx)` returns. It does not look at the account, its
permissions or the scope of a token. See
"A check inside your own writes" in
[changes during a sign-in](docs/account-changes.md).

## The UserStore contract

```go
type UserStore interface {
    UserByUsername(ctx, username) (User, error)  // username trimmed and lower-cased; ErrNotFound
    UserByID(ctx, id) (User, error)               // ErrNotFound, for a disabled user too
    UserByIdentity(ctx, issuer, subject) (User, error) // never by e-mail; ErrNotFound
    CreateFederated(ctx, oidc.Claims) (User, error)    // first SSO sign-in; only after WithJIT rules allow
    ReplacePasswordHash(ctx, userID, oldHash, newHash) (bool, error) // CAS
    BeginTOTP(ctx, userID, secret []byte) error        // pending; ErrTOTPEnabled when on
    EnableTOTP(ctx, userID, secret []byte, step int64, recovery [][]byte) (bool, error) // CAS
    DisableTOTP(ctx, userID) error                     // deletes secret, step, recovery codes
    AdvanceTOTPStep(ctx, userID, prev, next int64) (bool, error) // CAS: the replay guard
    UnusedRecoveryCodes(ctx, userID) ([]RecoveryCode, error)
    UseRecoveryCode(ctx, userID, codeID string, digest []byte) (bool, error) // CAS on ID and digest: single use
    ReplaceRecoveryCodes(ctx, userID, digests [][]byte) error // atomic
}
```

The three compare-and-swap methods (`AdvanceTOTPStep`, `UseRecoveryCode`,
`ReplacePasswordHash`) must be single atomic statements
(`UPDATE ... WHERE last_step = ?`, checking rows affected): that is what makes
a recovery code usable once and a TOTP code unusable twice, even when two
requests race. `User.TOTPSecret` is stored exactly as given (sealed when you
configure a `Sealer`). Grants are not part of the store: the service's
`rbac.Engine` has its own loader, and after `CreateFederated` the API calls
`RBAC.Reload`, so give the new user a role in the same transaction.

A disabled user must give `ErrNotFound` from `UserByID`: that is how their
sessions, API tokens and open event streams stop working, and how a sign-in
that is in progress is refused.

After storing a session or token the API reads the account again, so a password
reset that races with a password sign-in, and a disable or delete that races
with any sign-in, leaves nothing behind. Your
lookups must show a committed change at once, and a reset, disable or delete
must commit the account change first, end the user's sessions second and revoke
their tokens third. One transaction for both is enough only with sessions in the
same serialized database; otherwise end the sessions again after the commit.
The exact guarantee and its limits are in
[changes during a sign-in](docs/account-changes.md).

A store can also confirm, inside the transaction of an account or API token
write, that the session which asks for it is still live: call the check that
`ChangeCheckFrom(ctx)` returns. `webapitest.RunChangeCheck` proves it for a
user store. See
"A check inside the write" in
[changes during a sign-in](docs/account-changes.md).

With `webapi.WithStrictAudit()` a request fails when its audit event cannot be
stored. A store can then write the event of a change in the transaction of the
change: call the record that `ChangeRecordFrom(ctx)` returns, last.
`webapitest.RunChangeRecord` proves it. Sign-ins and new tokens are recorded
before the client gets them, and ending sessions never waits for the log. See
"Audit events stored with the change" in
[changes during a sign-in](docs/account-changes.md).

Check your implementation with `webapitest.Run`; `webapitest.MemoryStore` is a
complete in-memory one for tests.

## An SPA sketch

```js
let csrf = null;

async function api(path, { method = 'GET', body } = {}) {
  const res = await fetch('/auth' + path, {
    method,
    credentials: 'include',            // send the session cookie
    headers: {
      ...(body ? { 'Content-Type': 'application/json' } : {}),
      ...(method !== 'GET' && csrf ? { 'X-CSRF-Token': csrf } : {}),
    },
    body: body ? JSON.stringify(body) : undefined,
  });
  if (res.status === 204) return null;
  const doc = await res.json();
  if (!res.ok) throw Object.assign(new Error(doc.detail), { status: res.status, code: doc.code, retryAfter: res.headers.get('Retry-After') });
  if (doc.csrf_token) csrf = doc.csrf_token;       // changes whenever the session rotates
  if (doc.me?.csrf_token) csrf = doc.me.csrf_token;
  return doc;
}

// Page load: who am I, and which SSO buttons exist?
const me = await api('/me');

// Sign in; handle the second factor.
let s = await api('/login', { method: 'POST', body: { username, password } });
if (s.mfa_required) s = await api('/login/2fa', { method: 'POST', body: { code } });

// Step-up: retry once after the user re-enters the password or code.
async function withStepUp(call) {
  try { return await call(); } catch (e) {
    if (e.code === 'reauth_required') await api('/reauth', { method: 'POST', body: { password: await askPassword() } });
    else if (e.code === 'mfa_required') await api('/reauth', { method: 'POST', body: { code: await askCode() } });
    else throw e;
    return call();
  }
}
const issued = await withStepUp(() => api('/tokens', { method: 'POST', body: { name: 'ci' } }));
console.log(issued.token); // shown once

// SSO: navigate the whole page, the callback redirects back into the SPA.
location.href = '/auth/sso/' + provider.id + '/start?next=' + encodeURIComponent(location.pathname);
```

After an SSO redirect the SPA has no response body, so it calls `/me` to get
the session document and the CSRF token. Pages must be served from the
`PublicURL` origin (or behind a proxy that makes the API same-origin): the
session cookie is `SameSite=Lax`, `HttpOnly`, and `__Host-` prefixed over
HTTPS.

## OpenAPI

`api.OpenAPI()` returns an OpenAPI 3.1 document of the endpoints this
configuration mounts, with schema names starting with `Auth` and descriptions
of its operations and fields. Serve it at a URL of its own; see [API clients and event streams](docs/clients-and-streams.md).

## Guides

- [API clients and event streams](docs/clients-and-streams.md): `Authenticate`, audit attribution, `EndWithSession` and `OpenAPI`.
- [Configuration](docs/configuration.md): every option, defaults and what to set in production.
- [Threat model](docs/threat-model.md): what each protection stops and what is out of scope.
