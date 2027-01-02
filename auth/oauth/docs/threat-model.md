---
title: Threat model
weight: 50
summary: "What the OAuth server defends against, what it leaves to the application, and why its defaults are what they are."
---

## Assets

- **Authorization codes, access and refresh tokens**: bearer credentials.
- **The grant table**: who approved what for which client.
- **Client secrets** (static or registered) **and HMAC keys**, when used.
- **The user's consent**: a decision that must be informed and deliberate.

## Threats and mitigations

| Threat | Mitigation | Left to the application |
| ------ | ---------- | ----------------------- |
| Code interception or injection | PKCE with S256 always; code bound to client, redirect URI and verifier; 60 s, single use. The bindings are checked *before* the code is consumed, so someone who only saw a code cannot spend it or make the real exchange look like a replay | Serve the authorization endpoint only over https |
| Code replay | Atomic single use; a replay revokes the grant it created, also after the code has expired (a code that expired unused is only refused) | Alert on `EventReuseDetected` |
| Open redirect, token leak to another site | Exact redirect matching; any-port only for `127.0.0.1` and `[::1]` (`localhost` is refused unless `WithLocalhostRedirects`, see [the clients guide](clients.md#localhost-redirects)); scheme deny-list and reverse-domain private-use schemes; https or loopback only; optional host allow-list; repeated authorization parameters refused with a direct error; untrusted redirects are never followed with an error | Choose `WithRedirectHosts` when your clients are known |
| Stolen refresh token | Rotation on every use; reuse revokes the grant, with no grace period by default. `WithRefreshRepeat` trades part of this away, see [below](#repeated-refresh-tokens) | Show connected apps; offer revocation; alert on `EventReuseDetected` |
| Revocation lost after a reuse | A reused code or token is a result of `TokenTx`, not an error, so the transaction that revokes the grant commits. A failing audit hook or a client that hangs up does not undo it (see [transactions](transactions.md#a-reused-code-or-refresh-token)) | With `TokenTx`, commit on `TokenResult.Refused` and do not tie the transaction to the request's cancellation |
| Change without an audit entry | `WithAuditTx` writes in the change's transaction, and its error rolls the change back; it requires `WithTransactor`. The exception is the revocation after a reuse, which commits without the entry | Have the hook write to the store's own database, so that one transaction covers both; monitor the hook's errors |
| Token for another service (confused deputy) | Tokens bound to one resource; `Authenticate` refuses others; `resource` checked at every endpoint | Serve one resource per server |
| Malicious dynamic client impersonating a known app | Consent shows the redirect host and labels names as client-claimed; unvetted sources are flagged | Display them prominently and escaped |
| Pending request floods | Per-address bucket on `Authorize` plus a shared ceiling (5 per second, burst 100); requests expire after 10 minutes; `MemoryStore` holds at most `MaxRequests` (10000) live ones and answers 429 beyond that, a store may return `ErrStoreFull` for the same | Run `Server.Purge` periodically, most of all with a shared store; bound pending requests in your own store (a count check in `PutRequest` is enough); keep the ceiling when you replace `Limits.Authorize` (see below) |
| Registration floods | Per-address bucket (IPv6 per /64); cap on unused clients with oldest-first eviction | Tune `WithLimits`; use a shared store for multiple processes |
| SSRF and fetch amplification through client metadata documents | netpolicy: dial-time address checks, no proxy, no redirects, 32 KiB, JSON only; shape of the URL validated first; bounded in-memory cache (positive up to 5 min, negative 30 s limited to 64 entries so junk URLs cannot evict good ones, 256 entries), a 4 s fetch timeout, at most 2 fetches in flight per requester address (IPv6 per /64) and 8 in total. Many addresses can still fill the 8 slots, so uncached clients may see 429 during such an attack; cached ones are unaffected | Keep the zero policy in production |
| Weak or leaked tokens | 256 random bits, only digests stored, optional keyed HMAC | Keep keys outside the database |
| Database leak | Digests only; secrets never stored | Encrypt backups |
| Learning why a token failed | `Authenticate` returns one `ErrInvalidToken`; token errors are generic | Answer 401 uniformly |
| Guessing client secrets | Digest compare in constant time; persistent exponential backoff per client and per address; registered secrets are 256 random bits | Generate static secrets randomly (at least 32 bytes are required); keep the per-client key if imported secrets are guessable |
| Locking a client out by its ID | `WithClientAuthPerAddress` counts per client and address together (see [the clients guide](clients.md#lockout-by-client-id)) | Turn it on when client IDs are public |
| Learning which client IDs exist | A secret for an unknown or public client costs the steps of a wrong one | Not fully hidden: confidential clients and all other IDs are throttled under separate keys, so a blocked address can tell them apart by 429 and 401. An ID that `WithClientIDs` does not accept, an `oauth_cl_` one and a static confidential client skip the store read, and static secrets skip the configured hasher, so timing can show the ID format or that a client is static |
| A deleted or changed managed client still getting access | `DeleteClient` revokes its grants; `Decide` checks the client and redirect URI again | Authorize management yourself |
| Leaked registered client secret | Rotation with no grace period ends it at once; only digests are stored | Authorize rotation yourself; revoke doubtful grants |
| Secrets in logs | Errors, descriptions and audit events never contain tokens, codes, handles or verifiers | Do not log request bodies or `Authorization` headers |
| Cross-origin abuse of endpoints | No cookies are used; CORS is open on purpose | Protect your consent form against CSRF |
| Consent clickjacking and CSRF | Not in scope of this module | Frame-deny headers and a CSRF token on the decision form |

## Pending requests and the store's cap

A per-address limit does not protect a global cap. An attacker with many
addresses (one IPv6 /48 holds 65536 /64 networks, each with its own bucket)
can park requests faster than they expire, fill the store and make every user
get 429 until the oldest request expires. `Authorize` needs no session, so
this works without credentials. The arithmetic for the defaults: the ceiling
admits a burst of 100 plus 5 per second, so at most 100 + 5 × 600 s = 3100
requests are live within the 10-minute request TTL, below the 10000 of
`MemoryStore`. When you replace `Limits.Authorize`, build it with
`ratelimit.WithCeiling(rate, burst)` so that `burst + rate × TTL` stays below
your store's bound, or require a session before calling `Authorize`. `Server.Purge`
removes expired pending requests at once (a store opts in with
`RequestPurger`; `MemoryStore` does), and `MemoryStore` also drops expired
ones when it is full.

## Design choices

- **Refresh tokens follow the registered `grant_types`.** A client that
  registered (or whose metadata document lists) `grant_types` without
  `refresh_token` gets no refresh token, and its grants refuse the
  `refresh_token` grant. The flag travels as `NoRefresh` on `Client`,
  `PendingRequest` and `Grant`, so a store must persist it; a store that
  drops it fails open and issues refresh tokens. Tokens are bound to the server's resource at every step: a
  grant made for another resource (after `WithResource` changed) gets no new
  tokens.
- **No `plain` PKCE, no implicit or password grants, no client credentials.**
  They do not exist in OAuth 2.1 and would only add attack surface.
- **A replayed code ends the grant, even when the replay races the real
  exchange.** A client that submits one code twice at the same time may lose
  both; it simply authorizes again.
- **No grace period for refresh rotation by default.** A client that loses the
  response to a refresh must re-authorize; the alternative leaves a window in
  which a stolen token and the real one both work.
  [`WithRefreshRepeat`](#repeated-refresh-tokens) is that alternative, for
  applications that choose it.
- **Scope narrows, never widens.** The user may grant fewer scopes than
  requested; a refresh may ask for a narrower access token, while the refresh
  token keeps the grant (RFC 6749 section 6). Narrowing needs a `GrantStore`,
  which keeps the scope of each token. Nothing adds a scope to a grant.
  Narrowing covers `Grant.Scopes` only: a narrowed token still carries the
  whole application payload (`Grant.Scope`), so an application that uses
  narrowing should authorize from `Scopes`, not from the payload.
- **No choice never means everything.** `OnlyScopes()` with no names is an
  error for a request with scopes, a client limited to a list never gets a
  grant without scopes, and an empty `GrantSelector` revokes nothing.
- **Grants without an end date** (`NoExpiry`) rest on revocation: access and
  refresh tokens still expire, and `FindGrants` with `LastUsedAt` shows the
  idle ones.
- **Revoking any token revokes its grant.** Simpler to reason about, and the
  safe direction when a client reports a token as compromised.
- **Public clients by default for registered clients.** A secret handed to an
  unvetted client does not identify it. `WithConfidentialClients` is for
  applications whose clients keep a secret and want codes and refresh tokens
  bound to it as well. A lost record of a confidential (`_cc_`) client, or of an
  ID that `WithClientIDs` accepts, fails closed: it gets no tokens, instead of
  becoming a public client.

## Repeated refresh tokens

Some clients repeat a refresh token: after a lost response, or with requests
sent in parallel. By default that revokes the grant. With
`WithRefreshRepeat`, whoever holds a used refresh token can get a pair of
their own while the replacement is unused, and for 10 seconds after the
rotation (never after the window, and not once a replacement refresh token was
exchanged). This is noticed only when the second refresh token of that rotation
is exchanged. Until then both parties have access. Public clients are not
protected by client authentication here. Prefer the default unless your clients
lose responses, and alert on `reuse_detected` with the reason
`repeated_refresh`.

What that costs, compared with the default:

- A thief who uses the old token first, or within 10 seconds after the honest
  client did, is noticed later: at the second refresh of the two pairs, not at
  the first repeat.
- A thief whose pair is never set against another refresh is not noticed: if
  the honest client never comes back, the thief keeps the grant until its end,
  and if the thief never refreshes, they have one access token's life. The
  first holds without the option too.
- After the second refresh revoked the grant, both have to authorize again.
  Which of the two was the thief cannot be told.

The first use of an access token is written by `Server.Authenticate`. If it is
not seen (tokens checked by reading the table directly, a process that runs
without the option, a failed write, reported to `WithErrorHook`), the old
token stays repeatable until a replacement refresh token is exchanged or the
window ends. So every process that serves the token endpoint or authenticates
on the same store must use the same window.

At most 20 repeats of one token are accepted. A further one within 10 seconds
of the rotation, as in a burst of parallel requests, is refused and the grant
kept; later it revokes the grant, like every other repeat. That leaves one
case in which the honest client's request is not noticed: a thief rotates the
token first and spends the limit, and the honest client's only request comes
within 10 seconds of the thief's rotation. The request is refused without a
`reuse_detected` event, and the thief keeps the grant. Many
`refresh_repeated` events for one grant in a short time are worth an alert.
Revoking the grant, or any of its tokens, ends every pair.

## Timing and comparisons

Codes, tokens and handles are looked up by digest, so lookup timing reveals
nothing about a secret an attacker does not already hold. The PKCE verifier
and client secrets are compared with constant-time functions
(`crypto/subtle`) over fixed-length digests.

## Out of scope

User authentication, MFA and sessions (see `auth/session`, `auth/password`,
`auth/otp`), WebAuthn, token introspection, JWT access tokens, DPoP and
mutual TLS, and multi-resource audiences.
