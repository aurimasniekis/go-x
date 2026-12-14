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
| `RecoveryKey` | yes | 32+ bytes keying the recovery code digests. Keep it stable: changing it invalidates every stored recovery code. |
| `Hasher` | no | `*password.Hasher`; default is the library's Argon2id defaults. |
| `Tokens` | no | `*token.Manager[webapi.TokenScope]`; without it the token endpoints are not mounted and `Bearer` refuses every token. |

## Options

| Option | Default |
| ------ | ------- |
| `WithPrefix` | `/auth` |
| `WithCookie` | name `session`, `Secure` and `__Host-` when `PublicURL` is https |
| `WithLogger` | silent |
| `WithRecorder` | no audit events |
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
| `WithSSOStartLimit` | 1 start per 2 s per network, burst 10 |
| `WithSSOSecondFactor` | off: SSO skips the local TOTP |
| `WithTokenTTL` | 30 days default, 365 days longest |

## SSO setup

Build the `oidc.Client` with the redirect URI
`<PublicURL><prefix>/sso/<provider id>/callback` and register the same URI at
the provider. Provider IDs are URL segments: `[a-z0-9][a-z0-9_-]{0,31}`. A
provider that vouches for the user also vouches for any second factor it asks
for: the local TOTP applies to password sign-ins only, unless you set
`WithSSOSecondFactor(true)`. To make an SSO user's
step-up work without a password, the SPA sends them to
`/sso/<id>/start?reauth=1`.

## Roles of new SSO users

`CreateFederated` must give the new user a role in the same transaction as
the account: the API reloads the RBAC engine right after it, and a user
without a grant has no permissions.
