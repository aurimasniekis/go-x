# authspa

A single-page app flow on top of [auth/webapi](../../auth/webapi/README.md): a
small Go server mounts the JSON sign-in API and serves a static page written
in plain JavaScript (no build step) that signs in with and without a TOTP
second factor, enrolls and uses recovery codes, calls the service's own
routes with the CSRF header, and signs out.

It is the SPA counterpart of [authwebapp](../authwebapp/README.md), which
does the same job with server-rendered pages.

## Run

```sh
cd examples/authspa
go run .                  # everything in memory
go run . -db authspa.db   # users, sessions, tokens and throttling in SQLite
```

Open <http://localhost:8080> and sign in as `alice` with
`correct horse battery staple` (a demo account created at start). With
`-db`, set `AUTHSPA_SECRET` (32 bytes or more) so that sessions and recovery
codes survive a restart; without it a random secret is made for each run.

Things to try, in order:

1. Sign in, add a note, then press **POST without the CSRF header**: the
   server answers 403 `csrf_failed`. The request log under the page shows every
   call and whether it sent `X-CSRF-Token`.
2. **Turn two-factor on**: the page enrolls a secret and asks for a code. The
   page has a small demo authenticator (`web/totp.js`) that fills one in, so no
   phone is needed. Confirming shows ten recovery codes, once.
3. **Sign out** and sign in again: the password opens a *limited* session
   (`mfa_required`), which may only finish the second factor. Enter a code, or
   one recovery code (each works once).

```sh
go test ./...             # both modes, no network
```

## How it fits together

```mermaid
flowchart LR
    SPA["web/app.js<br/>fetch + X-CSRF-Token"] --> M["http.ServeMux"]
    M -->|"/auth/..."| API["webapi.API"]
    M -->|"/api/notes"| B["api.Browser() + RequirePermission"]
    M -->|"/"| S["embedded web/ files"]
    API --> U["UserStore"]
    API --> SM["session.Manager"]
    API --> TM["token.Manager"]
    API --> R["rbac.Engine"]
    SM --> ST["session.Store"]
    U --> DB[("memory or SQLite")]
    ST --> DB
```

| File           | What it shows                                                                                                                                                  |
| -------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `app.go`       | The wiring: one master secret, one derived key per purpose; `webapi.New`; the service's own routes behind `api.Browser()`; the `memory` and `sqlite` backends. |
| `userstore.go` | A `webapi.UserStore` on SQLite, with the three compare-and-swap methods as single `UPDATE` statements. It passes `webapitest.Run`.                             |
| `web/app.js`   | The client: one `api()` function that sends the cookie and the CSRF header, the second-factor step, the step-up retry.                                         |
| `web/totp.js`  | The demo authenticator (RFC 6238 over WebCrypto). Not for real use.                                                                                            |
| `main.go`      | Flags, signal handling and graceful shutdown around `run`.                                                                                                     |

### The two modes

|                               | memory (default)           | `-db path`          |
| ----------------------------- | -------------------------- | ------------------- |
| Users, recovery codes, grants | `webapitest.MemoryStore`   | `userstore.go`      |
| Sessions                      | `session.NewMemoryStore`   | `sqlstore.Sessions` |
| API tokens                    | `token.NewMemoryStore`     | `sqlstore.Tokens`   |
| Sign-in throttle              | `ratelimit.NewMemoryStore` | `sqlstore.Backoff`  |

`sqlstore.Install` creates the session, token and throttle tables;
the users, identities, recovery codes and grants tables are the application's
own (`userSchema` in `userstore.go`), because their shape is up to the service.
The memory mode forgets everything on restart, which `TestRestart` checks next
to the SQLite mode keeping the session.

### The sign-in flow

```mermaid
sequenceDiagram
    participant P as Page
    participant A as /auth API
    P->>A: GET /auth/me
    A-->>P: authenticated false, csrf_token
    P->>A: POST /auth/login (username, password)
    A-->>P: session cookie, csrf_token, mfa_required
    alt two-factor is on
        P->>A: POST /auth/login/2fa (code or recovery_code), X-CSRF-Token
        A-->>P: rotated session cookie, new csrf_token
    end
    P->>A: POST /api/notes, X-CSRF-Token
    A-->>P: 201
    P->>A: POST /auth/logout, X-CSRF-Token
    A-->>P: 204
```

The server never puts the session in JavaScript's reach: the cookie is
`HttpOnly` and `SameSite=Lax`. What the page does hold is the CSRF token. It
comes from every session document (`/me`, `/login`, `/login/2fa`, `/reauth`) and
changes whenever the session is rotated, so `api()` takes the newest one.

## What to copy

- `api()` and `withStepUp()` in `web/app.js`: the whole client contract.
- The route wiring in `app.go`: your own routes use the same
  `api.Browser()` chain, so they get the origin check and CSRF for free, and
  `api.RequirePermission` for authorization.
- `userstore.go` as a starting point for your own `UserStore`; run
  `webapitest.Run` against it, as `app_test.go` does.

## What a production app must add

- **Seal TOTP secrets**: pass `webapi.WithSealer` (a [keyring](../../keyring/README.md)
  sealer fits). Here they are stored as given.
- **HTTPS and the real origin**: set `PublicURL` to it and drop
  `WithLoopbackAlias`; cookies then get `Secure` and the `__Host-` prefix.
- **The client address**: behind a proxy, pass `webapi.WithClientIP` with the
  address your trusted proxy layer resolved.
- **Audit events**: pass `webapi.WithRecorder`.
- **Purge old rows**: run `sqlstore.Purge` from a periodic job.
- **A real sign-up or invitation flow**: the demo account is public knowledge.
- **A strict rollout of the secret**: keep `AUTHSPA_SECRET` in a secret store, never in the repository.

See the [auth/webapi threat model](../../auth/webapi/docs/threat-model.md) for
what each protection stops.
