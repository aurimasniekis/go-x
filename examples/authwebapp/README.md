# authwebapp

A runnable reference web app that shows how the go-x authentication modules fit
together: password sign-in, TOTP two-factor authentication with recovery codes,
"Sign in with SSO" through any OpenID Connect provider, sessions, API tokens and
role-based access, stored in SQLite and served with the go-x HTTP modules.

It is a reference, not a product: server-rendered HTML, a few hundred lines per
concern, and every shortcut named in the [production checklist](#production-checklist).

## Run

```sh
cd examples/authwebapp
go run .
```

Open <http://localhost:8080>, create an account (the first account becomes the
administrator) and look around: set up two-factor authentication, create an API
token, call `/api/me` with it.

```sh
go test ./...        # end-to-end tests, no network
```

Without a `secret_key` the app makes a random one at start, so every restart
signs everybody out. Set `AUTHAPP_SECRET_KEY` (32 characters or more) to keep sessions.

### Configuration

Settings come from an optional YAML file (`-config app.yaml`) and from
environment variables with the `AUTHAPP_` prefix, which win. A secret can also
be read from a file with a `_FILE` variable (`AUTHAPP_OIDC_CLIENT_SECRET_FILE`).
This is the [config](../../config/README.md) module at work.

| Setting (env variable)                              | Default                 | Meaning                                                         |
| --------------------------------------------------- | ----------------------- | --------------------------------------------------------------- |
| `addr` (`AUTHAPP_ADDR`)                             | `127.0.0.1:8080`        | Listen address.                                                 |
| `public_url` (`AUTHAPP_PUBLIC_URL`)                 | `http://localhost:8080` | Public origin: origin check, cookie flags, OIDC redirect URI.   |
| `database` (`AUTHAPP_DATABASE`)                     | `data/authapp.db`       | SQLite file; the directory is created.                          |
| `secret_key` (`AUTHAPP_SECRET_KEY`)                 | random per start        | Master secret, 32+ characters; per-purpose keys derive from it. |
| `trusted_proxies` (`AUTHAPP_TRUSTED_PROXIES`)       | none                    | CIDRs of reverse proxies whose `X-Forwarded-For` is believed.   |
| `oidc.issuer` (`AUTHAPP_OIDC_ISSUER`)               | none                    | Issuer URL of the OIDC provider.                                |
| `oidc.client_id` (`AUTHAPP_OIDC_CLIENT_ID`)         | none                    | Client ID registered with the provider.                         |
| `oidc.client_secret` (`AUTHAPP_OIDC_CLIENT_SECRET`) | none                    | Client secret registered with the provider.                     |
| `oidc.name` (`AUTHAPP_OIDC_NAME`)                   | `SSO`                   | Label of the sign-in button.                                    |
| `oidc.dev_insecure_network`                         | `false`                 | Development only: allow an HTTP provider on a private address.  |

The "Sign in with SSO" button appears when issuer, client ID and client secret
are all set. Register `<public_url>/auth/sso/callback` as the redirect URI at
the provider. Nothing in the repository holds a real value.

```sh
AUTHAPP_OIDC_ISSUER=https://idp.example.com \
AUTHAPP_OIDC_CLIENT_ID=my-client \
AUTHAPP_OIDC_CLIENT_SECRET_FILE=/path/to/client-secret \
go run .
```

By default the OIDC client talks only HTTPS to public addresses (that is the
`auth/oidc` default, enforced through `netpolicy`). To try the app against an
identity provider on your own machine, set `AUTHAPP_OIDC_DEV_INSECURE_NETWORK=true`;
the app logs a warning. The tests need no provider at all: they run a fake one
in process.

## Architecture

```mermaid
flowchart LR
    B[Browser] -->|forms, cookie| MW
    C[API client] -->|Bearer token| MW
    subgraph App["authwebapp"]
        MW["httpmw chain<br/>request ID, client IP, headers, access log, recover, body limit"]
        MW --> SM["auth/session middleware<br/>cookie, origin check, CSRF"]
        MW --> API["bearer handlers"]
        SM --> H["browser handlers"]
        H --> PW["auth/password<br/>Argon2id"]
        H --> OTP["auth/otp<br/>TOTP, recovery codes"]
        H --> OIDC["auth/oidc<br/>SSO client"]
        H --> RL["ratelimit<br/>login backoff, sign-up bucket"]
        H --> RB["auth/rbac<br/>roles, grants"]
        API --> TK["auth/token<br/>API tokens"]
        API --> RB
        H --> TK
        H --> AU["audit<br/>security events"]
        API --> AU
    end
    OIDC -->|discovery, code exchange| IdP[(OIDC provider)]
    H --> DB[("SQLite<br/>sqlitedb + sqlmigrate")]
    TK --> DB
    SM --> DB
    RB --> DB
    AU --> LOG[(structured log)]
```

| Concern                    | Module(s)                                 | Where                                                 |
| -------------------------- | ----------------------------------------- | ----------------------------------------------------- |
| Password hashing, policy   | `auth/password`                           | `handlers_auth.go` (sign-up, login, rehash)           |
| Second factor              | `auth/otp`                                | `handlers_auth.go` (challenge), `handlers_account.go` |
| Single sign-on             | `auth/oidc`                               | `handlers_sso.go`                                     |
| Sessions, cookies, CSRF    | `auth/session`, `auth/sqlstore`           | `app.go` (wiring and the SQLite session store)        |
| API tokens                 | `auth/token`, `auth/sqlstore`             | `handlers_account.go`, `handlers_admin.go`, `app.go`  |
| Roles and permissions      | `auth/rbac`                               | `app.go` (policy), `store_user.go` (grants), handlers |
| Login throttling           | `ratelimit`                               | `handlers_auth.go`                                    |
| Security events            | `audit`                                   | `App.record` in `app.go`                              |
| Storage and schema         | `sqlitedb`, `sqlmigrate`, `auth/sqlstore` | `migrations/*.sql`, `store_user.go`                   |
| HTTP server and middleware | `httpserver`, `httpmw`                    | `main.go`, `App.Handler`                              |
| Configuration              | `config`                                  | `config.go`                                           |

`auth/oauth` is not used: it is an OAuth authorization server (for apps that
hand out tokens to other clients), while this app is only an OIDC client of one.
`ulid` makes the IDs.

### The two kinds of caller

Browsers use cookie sessions: every unsafe request must come from the app's own
origin and carry the session's CSRF token. API clients use bearer tokens and no
cookies, so they are routed around the session middleware and need no CSRF
protection. Both ask the same RBAC engine, with permissions such as
`account:read` and `users:manage` instead of role names.

### Storage

`migrations/` holds numbered SQL files, embedded in the binary and applied at
start by `sqlmigrate`, each in its own transaction. `sqlitedb` provides the
single-writer, many-reader connection pool; every write goes through
`db.Tx`. Tables: `users`, `identities` (SSO links), `recovery_codes`, `grants`,
`sessions` and `api_tokens`. The migrations hold the application's own
tables (`users`, `identities`, `recovery_codes`, `grants`); the session and
token tables, and their stores, come from
[auth/sqlstore](../../auth/sqlstore/README.md) (`sqlstore.Install` runs after the
migrations, `sqlstore.Sessions` and `sqlstore.Tokens` plug into the managers),
which is checked by the modules' conformance suites. A database created by an
earlier version of this example, which had its own `0002` and `0003`
migrations, is newer than the migrations known now: delete it, it is only a demo.

## Flows

### Sign-up and password sign-in

```mermaid
sequenceDiagram
    participant B as Browser
    participant A as App
    participant D as SQLite
    B->>A: POST /login (username, password)
    A->>A: ratelimit.Backoff.Attempt(account key, network key)
    alt blocked
        A-->>B: 429 + Retry-After
    else allowed
        A->>D: load user
        A->>A: Hasher.Verify (VerifyDummy when the user is unknown)
        alt wrong
            A->>A: attempt.Fail, audit login/failure
            A-->>B: 401
        else right
            A->>A: attempt.Succeed (reset the account key)
            A->>D: sessions.Create (Limited when TOTP is on)
            A-->>B: 303 + session cookie
        end
    end
```

- Sign-up checks the username, then `Hasher.Hash` enforces the password
  policy (12 characters minimum, 1024 bytes maximum, never truncated). The
  first account created gets the `admin` role, later ones `member`.
- Unknown users cost as much time as wrong passwords (`VerifyDummy`), and every
  verification error counts as a failed login. A hash made with older parameters
  is replaced after a successful login (`needsRehash`, compare-and-swap).
- Failures are counted per account and per network. After three free failures
  the wait grows 1 s, 2 s, 4 s ... up to 15 minutes. The attempt is recorded
  before the password is checked, so parallel guesses gain nothing.
- Signing in always creates a new session and revokes the one the browser
  presented, so a planted cookie cannot survive sign-in.
- `next` goes through `session.SafeRedirect`: only local paths are followed.

### Two-factor authentication with TOTP

```mermaid
sequenceDiagram
    participant B as Browser
    participant A as App
    Note over B,A: Enrolment (signed in)
    B->>A: GET /account/2fa
    A-->>B: new secret (stored, not yet enabled), setup key and otpauth link
    B->>A: POST /account/2fa/enable (first code)
    A->>A: totp.Verify, 10 recovery codes, store keyed digests
    A->>A: sessions.Rotate (MFA = true)
    A-->>B: recovery codes, shown once
    Note over B,A: Sign-in with the factor on
    B->>A: POST /login (password right)
    A-->>B: 303 /login/2fa, session is Limited
    B->>A: POST /login/2fa (code or recovery code)
    A->>A: verify, then advance the stored step with a compare-and-swap
    A->>A: sessions.Rotate (MFA = true, no longer Limited)
    A-->>B: 303 /account + new cookie
```

- A **limited** session proves the password only. `authed` sends it to
  `/login/2fa` from every other page, and `RequireRecent` refuses it.
- `totp.Verify` takes the last redeemed step. The step is stored with an
  `UPDATE ... WHERE totp_last_step = ?`, so a code works once, even if two
  requests race. A code is also checked against the throttle: six digits are
  guessable without one.
- Recovery codes are shown once; the database holds HMAC digests under a
  derived key. Entering one marks it used; typing it in capitals or without
  hyphens works (`otp.MatchRecovery` normalizes).
- Turning the factor off asks for a current code. Creating an API token asks for
  a recent sign-in and, with the factor on, a recent second factor
  (`sessions.RequireRecent`).
- The otpauth link is shown as text; add a QR code library if you want a QR
  image.

### Sign in with SSO (OpenID Connect)

```mermaid
sequenceDiagram
    participant B as Browser
    participant A as App
    participant P as OIDC provider
    B->>A: GET /auth/sso/start
    A->>A: client.Start (state, nonce, PKCE, stores digests)
    A-->>B: 303 to the provider + binding cookie
    B->>P: authorize, sign in
    P-->>B: 302 /auth/sso/callback?code=...&state=...
    B->>A: GET /auth/sso/callback (+ binding cookie)
    A->>P: discovery, code exchange, key set
    A->>A: client.Callback: state, binding, ID token checks
    A->>A: find the user by (issuer, subject), or create one
    A-->>B: 303 /account + session cookie (method "oidc")
```

- `auth/oidc` does the protocol: single-use state, nonce, PKCE (S256), binding
  cookie, HTTPS-only discovery, signature and claim checks. The app does what the
  module leaves to it: finding or creating the account, the session and roles.
- The account is found by **(issuer, subject)**, stored in `identities`. The
  e-mail address is never used to match an existing account, because providers
  differ in whether they verify it.
- The first SSO sign-in creates an account (no password) named after the
  `preferred_username` or the local part of the e-mail address. The provider
  vouches for the person, so the local TOTP applies to password sign-ins only.
- A failed callback shows a generic message; the reason goes to the log and the
  audit trail.

### Sessions

`auth/session` keeps the cookie token (256 random bits) out of the database:
only a keyed digest is stored. Idle (30 minutes) and absolute (12 hours)
lifetimes, rotation on privilege changes, "sign out everywhere else"
(`RevokeUser`) and a CSRF token derived per session come with it. The cookie is
`HttpOnly`, `SameSite=Lax`, and `Secure` with the `__Host-` prefix when
`public_url` is HTTPS. Forms send the CSRF token in a hidden field.

### API tokens and roles

- `POST /account/tokens` issues `authapp_at_...` tokens with a name and scopes
  (`account:read`, `users:read`). The raw token is shown once; the database
  holds a keyed digest. A token can carry only permissions its owner holds
  (`rbac.Covers`).
- `GET /api/me` needs `account:read`, `GET /api/users` needs `users:read`. A token's
  effective rights are its scope **capped** by what the owner holds now
  (`rbac.Cap`), so demoting the owner shrinks their tokens at once.
- Every refused token gives the same `401`; the reason is only in the audit trail.
- `/admin/users` (permission `users:manage`) lists users and changes roles. The
  change is written to `grants` and the engine reloads atomically
  (`Engine.Reload`). Admins cannot change their own role, which keeps the last
  admin from demoting themselves.

```sh
curl -H "Authorization: Bearer authapp_at_..." http://localhost:8080/api/me
```

### Audit events

Sign-ups, sign-ins (success, failure, throttled), second-factor results, recovery
code use, enrolment, token issue and revoke, role changes, denied access and
blocked cross-site requests are recorded with the actor, the request ID and the
client address. `main.go` writes them to the structured log; tests collect them
in memory. Passwords, codes and tokens are never part of an event.

## Tests

`go test ./...` runs everything in process: a real HTTP server on loopback, a
temporary SQLite database per test, a cookie-keeping test browser, and a fake
OIDC provider (`oidctest`). No network, no sleeps. The tests cover:

- sign-up, sign-in, sign-out, duplicate names, the password policy and safe `next`;
- the origin and CSRF checks, and login throttling with `Retry-After`;
- TOTP enrolment, the limited session, a wrong code, replay of a code, recovery
  codes and turning the factor off (the TOTP clock is injected, so the tests move
  it instead of waiting);
- SSO sign-in against the fake provider, account reuse, a missing binding cookie
  and a forged state;
- API tokens, scopes, role changes taking effect, revocation and audit events;
- the session and token stores against the modules' conformance suites;
- configuration loading.

## What to copy

- `App` wiring in `app.go`: one place that builds each module from settings and
  derived keys, with a `Deps` struct for what tests replace.
- The two stores (`store_session.go`, `store_token.go`): a SQL `session.Store` and
  `token.Store` you can adapt to PostgreSQL by changing the placeholders and times.
- `go.mod` requires released go-x versions, as your own project would. The
  repository's workspace (`make work`) swaps in the code at HEAD for local
  development; CI builds the example both ways.

## Production checklist

This is what the example leaves out, or does in the simplest possible way.

### Secrets and keys

- [ ] Set a stable `secret_key` from a secret store, and plan rotation. The
      session and token hashers support several key versions, so keys can rotate
      without signing everyone out.
- [ ] Seal the TOTP secret at rest (for example AES-256-GCM with a key from a
      secret manager) instead of storing it as is. A database leak must not
      hand out second factors.
- [ ] Seal the PKCE verifier in the OIDC state store (`oidc.WithSealer`).
- [ ] Never commit the client secret; read it from the environment or a mounted file.

### Transport and browser

- [ ] Serve HTTPS only: terminate TLS in the app (`httpserver.Config.TLS`) or at a
      proxy, and set `public_url` to the `https://` origin so cookies become
      `Secure` with the `__Host-` prefix and HSTS is sent.
- [ ] Set `trusted_proxies` to exactly your proxies. A wrong list lets clients
      fake their address in the throttle, the audit trail and token source checks.
- [ ] Review the Content-Security-Policy (`httpmw.SecurityConfig.CSP`) when you add
      scripts, images or fonts. The example needs only a nonce for its inline style.

### Accounts

- [ ] Verify e-mail addresses and add password reset and account recovery. They are
      the weakest link of every password system, and the example has neither.
- [ ] Decide how sign-up works: open, invite only, or SSO only. The example is
      open, and the first account becomes the administrator; seed the first admin
      explicitly instead.
- [ ] Return a generic message for taken usernames, or accept the enumeration;
      the example says "taken".
- [ ] Offer passkeys or a second TOTP-independent factor, notify users of
      sign-ins from new devices, and let them list and revoke sessions one by one
      (`Manager.List`, `RevokeID`).
- [ ] Handle SSO deliberately: the provider's sign-out, group-to-role mapping
      (`oidc.JITRules`, `Claims.Groups`), linking a provider identity to an
      existing account only after the user proves control of both, and what
      happens when the provider removes a user.
- [ ] Tune the Argon2id parameters to your hardware (`password.Calibrate`) and
      cap concurrency to your memory budget.

### State that must survive restarts and scale out

- [ ] The login throttle (`ratelimit.MemoryStore`) and the OIDC flow state
      (`oidc.MemoryStore`) live in memory: a restart forgets them, and several
      instances do not share them. Implement the stores over your database
      (`ratelimittest`, `oidctest.RunStateStore`) before running more than one
      instance.
- [ ] SQLite with `WithLock` means one process per database file. Move to a server
      database to scale out, and back up with `db.Snapshot`.
- [ ] Purge expired sessions on a schedule (`sqlstore.Purge`).

### Operations

- [ ] Keep audit events somewhere that the app cannot rewrite: ship the log, or
      use the tamper-evident store in `auditchain`. Alert on bursts of
      `login/failure` and `login/denied`.
- [ ] Add health and readiness endpoints, metrics, and request timeouts that fit
      your traffic. `httpserver` gives safe server timeouts by default.
- [ ] Add a QR code for the TOTP link and accessibility testing for the pages.
- [ ] Run the checks again after every dependency bump: `make check` builds the
      example both in the workspace and against released versions.
