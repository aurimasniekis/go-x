---
title: Threat model
weight: 20
summary: What each protection of the JSON sign-in API stops, and what stays the service's job.
---


| Threat | Protection |
| ------ | ---------- |
| Cross-site request forgery | Every unsafe request must carry `Origin` equal to `PublicURL` (or `Sec-Fetch-Site: same-origin`), including sign-in; every unsafe request with a session also needs its HMAC-derived CSRF token in `X-CSRF-Token`. The token changes with each session rotation. The session cookie is `SameSite=Lax`, `HttpOnly`. |
| CSRF on bearer routes | None needed: browsers never attach an `Authorization` header by themselves, and the bearer chain reads no cookies. |
| Password guessing | `ratelimit.Backoff` per account and per network, started before the password is checked, so parallel guesses get no extra tries. Reauthentication and password change share the account's keys. A blocked account refuses the right password too. |
| Account enumeration | An unknown user costs a dummy verification and gets the same 401 as a wrong password. |
| TOTP and recovery code guessing | Separate throttle keys (`mfa:<user>`, network). |
| TOTP replay | The last redeemed step is advanced by compare-and-swap; a code of an earlier or equal step fails, even from two racing requests. |
| Recovery code reuse | Marked used by compare-and-swap; codes are stored as keyed digests; compared in constant time. |
| Sign-in racing a password reset, disable or delete | The account is read again after a session or token is stored, before and after an identity link, and before a change of the account is stored; on a change what was stored or linked is taken back and the request refused. The service commits the change before it ends sessions. See [changes during a sign-in](account-changes.md) for the paths, what the service must do and the limits. |
| Account changes and the session that asks for them | The session and the account are checked before each change. A user store or token store that calls the API's `ChangeCheck` also checks them inside the transaction of the write. See [a check inside the write](account-changes.md#a-check-inside-the-write). |
| A change or a sign-in without an audit event | Off by default. With `WithStrictAudit` a user store or token store that calls the API's `ChangeRecord` stores the event in the transaction of the change, and a session or API token is recorded before the client gets it. A store without that support is not covered, and ending sessions never waits for the audit log. See [audit events stored with the change](account-changes.md). |
| Session fixation | A successful sign-in revokes any session the browser presents and always creates a new one; the second factor, reauthentication, password change and TOTP confirmation rotate the session. |
| Stolen session, sensitive actions | Step-up: password change, 2FA enrollment, token issue, linking and unlinking an SSO identity need a recent sign-in; token issue, disabling 2FA and regenerating recovery codes also need a recent second factor when it is on. Changing the password ends all other sessions. |
| Open redirect | `next` and the OIDC return path pass `session.SafeRedirect` (local paths only, not under the API prefix); failure and success paths are validated at start-up. |
| SSO login CSRF, code injection | State, nonce, PKCE and a per-browser binding cookie (from auth/oidc); the callback consumes the state once. |
| Account takeover through SSO | Identities are matched by (issuer, subject), never by e-mail; accounts are created only with `WithJIT` rules. A reauthentication or link flow must belong to the session and user that started it; linking needs a recent sign-in (and finishing it needs the second factor when the account has it on), is started by a CSRF-protected POST (a cross-site navigation cannot start a flow for the user) and makes the provider authenticate the user again, so a provider session the user did not choose cannot silently supply the identity. An identity owned by another user is never moved, and the store refuses to unlink a passwordless user's last identity atomically. Unlinking ends the other sessions of the identity's issuer: the session records that issuer, and a session without the record whose provider is not configured any more is ended too. Identity IDs (also in audit targets) are keyed with the recovery key, so the subject cannot be recovered from them by guessing. The audit details of a sign-in refused or failed after the claims were verified do hold the subject as it is. |
| Secrets at rest | TOTP secrets go through the `Sealer` bound to the user ID; password hashes are Argon2id; session and token digests are what the stores hold. |
| Secrets in logs | Passwords, codes, tokens and secrets are never logged or put in audit events; `User` prints without credentials. |
| Flooding SSO starts | Every start stores a flow record. Starts are rate limited per network (`WithSSOStartLimit`, default 1 per 2 s, burst 10), so one client cannot fill the flow store and refuse SSO to everyone; a client over the limit is sent back with `sso_error=rate_limited`. A distributed flood is still the store limit's job: give oidc a bounded store and purge it. |
| SSO skips the local second factor | By default a provider's sign-in is trusted, including its own MFA, so an account with local TOTP signs in through SSO without a code. For providers without MFA (consumer ones), turn on `WithSSOSecondFactor`: the session starts limited until a TOTP or recovery code is sent. |
| Unknown client address | When `WithClientIP` yields no valid address, throttled endpoints answer 503 instead of sharing one network bucket. |
| Streams outliving a sign-in | `EndWithSession` checks the session or token again (at once on a revocation signal, else every interval) and ends the stream on any failure to validate. Exception: a token stream does not run the token manager's owner check (`token.WithOwnerCheck`) again, so `UserByID` must return `ErrNotFound` for a disabled user, or their open stream lasts until the token expires or is revoked. |
| Cookie used behind a rejected token | `Authenticate` never falls back to the cookie when the request uses the Bearer scheme, in any of its `Authorization` headers. |
| Token abuse | Scope capped by the owner at issue and at use; revoked and expired tokens fail with one error; raw values appear only in the issue response. |

Not done, on purpose: a password change ends other sessions but not API tokens (revoke tokens separately), enabling 2FA ends no session, turning off one's own second factor keeps the other sessions too (it needs a recent second factor and locks the user out of nothing; `POST /logout/others` ends them), and a limited (2FA-pending) session lives as long as a normal one (throttling, not lifetime, limits guessing).

On the service's own routes a session or token is checked once, when the request's headers arrive, before the handler reads the body, so a revocation that comes while a slow body is still arriving does not stop that request; the server's `ReadTimeout` bounds how long the body may take. A write that must not outlive the caller's credential calls the `CallerCheck` first in its transaction, as [a check inside your own writes](account-changes.md#a-check-inside-your-own-writes) explains. A handler whose answer is sensitive can call it in the transaction it reads in, after it has read the body; the check writes nothing, so a read-only transaction can carry it.

Out of scope: TLS and security headers (use httpmw), proxy trust (supply
`WithClientIP`), password breach lists, device or location risk scoring, and
brute force that spreads over many networks and many accounts.
