---
title: Threat model
weight: 50
summary: "What the OAuth server defends against, what it leaves to the application, and why its defaults are what they are."
---

## Assets

- **Authorization codes, access and refresh tokens**: bearer credentials.
- **The grant table**: who approved what for which client.
- **Static client secrets and HMAC keys**, when used.
- **The user's consent**: a decision that must be informed and deliberate.

## Threats and mitigations

| Threat | Mitigation | Left to the application |
| ------ | ---------- | ----------------------- |
| Code interception or injection | PKCE with S256 always; code bound to client, redirect URI and verifier; 60 s, single use. The bindings are checked *before* the code is consumed, so someone who only saw a code cannot spend it or make the real exchange look like a replay | Serve the authorization endpoint only over https |
| Code replay | Atomic single use; a replay revokes the grant it created | Alert on `EventReuseDetected` |
| Open redirect, token leak to another site | Exact redirect matching; any-port only for `127.0.0.1` and `[::1]` (not `localhost`); scheme deny-list and reverse-domain private-use schemes; https or loopback only; optional host allow-list; repeated authorization parameters refused with a direct error; untrusted redirects are never followed with an error | Choose `WithRedirectHosts` when your clients are known |
| Stolen refresh token | Rotation on every use; reuse revokes the grant, no grace period | Show connected apps; offer revocation |
| Token for another service (confused deputy) | Tokens bound to one resource; `Authenticate` refuses others; `resource` checked at every endpoint | Serve one resource per server |
| Malicious dynamic client impersonating a known app | Consent shows the redirect host and labels names as client-claimed; unvetted sources are flagged | Display them prominently and escaped |
| Pending request floods | Per-address bucket on `Authorize`; requests expire after 10 minutes; `MemoryStore` holds at most `MaxRequests` (10000) live ones and answers 429 beyond that, a store may return `ErrStoreFull` for the same | Run `Server.Purge` periodically, most of all with a shared store; bound pending requests in your own store (a count check in `PutRequest` is enough) |
| Registration floods | Per-address bucket (IPv6 per /64); cap on unused clients with oldest-first eviction | Tune `WithLimits`; use a shared store for multiple processes |
| SSRF and fetch amplification through client metadata documents | netpolicy: dial-time address checks, no proxy, no redirects, 32 KiB, JSON only; shape of the URL validated first; bounded in-memory cache (positive up to 5 min, negative 30 s limited to 64 entries so junk URLs cannot evict good ones, 256 entries), a 4 s fetch timeout, at most 2 fetches in flight per requester address (IPv6 per /64) and 8 in total. Many addresses can still fill the 8 slots, so uncached clients may see 429 during such an attack; cached ones are unaffected | Keep the zero policy in production |
| Weak or leaked tokens | 256 random bits, only digests stored, optional keyed HMAC | Keep keys outside the database |
| Database leak | Digests only; secrets never stored | Encrypt backups |
| Learning why a token failed | `Authenticate` returns one `ErrInvalidToken`; token errors are generic | Answer 401 uniformly |
| Guessing static client secrets | SHA-256 compare in constant time; persistent exponential backoff per client and address | Secrets of at least 32 bytes are required; generate them randomly |
| Secrets in logs | Errors, descriptions and audit events never contain tokens, codes, handles or verifiers | Do not log request bodies or `Authorization` headers |
| Cross-origin abuse of endpoints | No cookies are used; CORS is open on purpose | Protect your consent form against CSRF |
| Consent clickjacking and CSRF | Not in scope of this module | Frame-deny headers and a CSRF token on the decision form |

## Design choices

- **Refresh tokens are issued whatever `grant_types` a client registered.** A
  dynamic client that leaves out `refresh_token` still receives one; it
  can ignore it. Tokens are bound to the server's resource at every step: a
  grant made for another resource (after `WithResource` changed) gets no new
  tokens.
- **No `plain` PKCE, no implicit or password grants, no client credentials.**
  They do not exist in OAuth 2.1 and would only add attack surface.
- **A replayed code ends the grant, even when the replay races the real
  exchange.** A client that submits one code twice at the same time may lose
  both; it simply authorizes again.
- **No grace period for refresh rotation.** A client that loses the response
  to a refresh must re-authorize; the alternative leaves a window in which a
  stolen token and the real one both work.
- **Scope cannot be narrowed at refresh.** Narrowing would need per-token
  scopes; the grant is the unit of consent.
- **Revoking any token revokes its grant.** Simpler to reason about, and the
  safe direction when a client reports a token as compromised.
- **Public clients for registered clients.** Registered secrets of unvetted
  clients protect nothing; confidential clients are operator-configured.

## Timing and comparisons

Codes, tokens and handles are looked up by digest, so lookup timing reveals
nothing about a secret an attacker does not already hold. The PKCE verifier
and static client secrets are compared with constant-time functions
(`crypto/subtle`) over fixed-length digests.

## Out of scope

User authentication, MFA and sessions (see `auth/session`, `auth/password`,
`auth/otp`), WebAuthn, token introspection, JWT access tokens, DPoP and
mutual TLS, and multi-resource audiences.
