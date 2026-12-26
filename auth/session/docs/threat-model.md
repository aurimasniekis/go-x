---
title: Threat model
weight: 40
summary: "What the session module defends against, what it leaves to the application, and the reasoning behind its defaults."
---

## Assets

- **Session tokens**: bearer credentials in the browser's cookie jar;
  whoever holds one is signed in as the user.
- **The session table**: digests, CSRF secrets and metadata.
- **HMAC keys**, when keyed digests are used.

## Threats and mitigations

| Threat | Mitigation | Left to the application |
| ------ | ---------- | ----------------------- |
| Guessing a token | 256 random bits from `crypto/rand` | Rate-limit requests per client |
| Database read leak | Only digests are stored; with `NewHMAC`, a leaked table cannot even confirm a stolen token | Keep the HMAC key out of the database |
| Database leak of CSRF secrets | A CSRF secret alone is useless without the session cookie | Protect the database |
| Token theft by script (XSS) | `HttpOnly` cookie, never in responses | Prevent XSS; set a Content Security Policy |
| Token theft on the network | `Secure` cookie; `__Host-` prefix | Serve only over HTTPS; send HSTS |
| Cookie planted by a subdomain or over HTTP | `__Host-` prefix: no `Domain`, `Path=/`, Secure only | Use `Secure` everywhere outside development |
| Session fixation | Sessions are created only after sign-in; `Rotate` on every privilege change revokes the old token | Rotate after a second factor and other privilege changes |
| Cross-site request forgery | Origin / Sec-Fetch-Site check on every unsafe request, plus a per-session HMAC CSRF token in a header; `SameSite=Lax` | Keep safe methods (GET, HEAD) free of side effects |
| Login CSRF | The origin check also applies to anonymous unsafe requests | — |
| Open redirect after sign-in | `SafeRedirect`: same-site paths only, strict and test-vector pinned | Pass every user-supplied target through it |
| Session renewed while all sessions are being ended | `Rotate` stores the new session before revoking the old one and refuses if that was already revoked; `RevokeUser` asks the store twice | Never read or revoke on a lagging replica |
| Stolen session used for long | Idle timeout 30 min, absolute lifetime 12 h, revocation, list of sessions per user | Show sessions to users; end them on password change |
| Sensitive action from an unattended session | `RequireRecent` with a 5-minute window, separately for a second factor | Decide which actions need it |
| Token kept valid by confirming the password | `Reauthenticate` keeps the token but never extends the absolute lifetime or finishes a limited session | Rotate on every privilege change |
| Session ID used as a credential | IDs are not secret; only `ValidateID` accepts one, and it signs nobody in | Pass only IDs the server stored itself |
| Second factor skipped | Limited sessions never pass `RequireRecent` | Keep limited sessions to the second-factor pages |
| Learning why a session failed | One unwrapped `ErrUnauthorized` for every refusal; reasons only in the audit hook | Return one response for all of them |
| Database outage signing everyone out | Store errors are not refusals; the middleware answers 500 and keeps the cookie | Monitor store errors |
| Late response signing the user out after a rotation | The middleware does not clear the cookie of a rotated session | Do not clear the cookie just because a request has no session |
| Secrets in logs | Errors and audit events never contain tokens, digests, CSRF tokens or secrets | Never log cookies or the CSRF header |
| Garbage or huge input | Token shape checked before hashing; CSRF length checked before comparing; User-Agent cut to 256 bytes | Limit header sizes |

## Timing

Lookups go by digest through a database index. Timing differences there
reveal at most something about the digest of the attacker's own input,
which does not help: finding a stored digest still needs a 256-bit
preimage. CSRF tokens are compared with `crypto/subtle`, in time that
does not depend on where they differ. The rules applied after the lookup
use data the attacker cannot choose and all end in the same error.

## Why these defaults

- **30 minutes idle, 12 hours absolute**: a working day without
  reauthentication, while an abandoned session dies quickly.
- **Touch at most once a minute**: avoids a write per request; the idle
  timeout may end up to a minute early.
- **5-minute reauthentication window**: long enough to finish one
  sensitive task after the prompt, short enough that an unattended
  browser cannot be used for one later.
- **Browser session cookie**: closing the browser forgets the session;
  the server-side lifetimes are the real limit either way.
- **Derived CSRF tokens**: nothing extra to store per page or form, the
  token changes with each rotation, and a leaked CSRF token does not
  reveal the session token.
- **Origin check always on**: modern browsers send `Origin` (or
  `Sec-Fetch-Site`) on unsafe requests, so it costs nothing and stops
  CSRF even where a token is missing.

## What the module does not do

- **Authorization**: which routes need a session, which a full one.
- **Credential checks**: passwords, second factors, federated sign-in.
- **Throttling** of sign-in and second-factor attempts.
- **Transport security**: HTTPS, HSTS, and a correct client address
  behind proxies.
- **Bearer tokens** for API clients: route them around the middleware.
