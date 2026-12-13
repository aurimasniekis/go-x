---
title: Threat model
weight: 40
summary: "What the module defends against, how, and what stays your application's job."
---

| Threat | Defence | Your part |
| ------ | ------- | --------- |
| Forged or replayed callback | random 256-bit state, stored as a digest, deleted on first use (also on failure), expires within 10 min | none |
| Login CSRF (attacker's code in the victim's browser) | binding cookie compared to a stored digest in constant time | set the cookie as documented, HttpOnly, Secure, SameSite=Lax |
| Authorization code interception | PKCE S256 always; verifier sealed at rest when a `Sealer` is configured | provide a `Sealer` for shared stores |
| Token replay and substitution | nonce checked in constant time; iss, aud, azp, exp, iat, nbf, at_hash checked | none |
| Algorithm confusion, `none` | allowlist RS256, ES256, EdDSA at parse time; a key must come from the provider's key set; exactly one signature | none |
| Mix-up attacks | issuer in discovery must equal the configured issuer; the `iss` callback parameter is checked when present, and required when the provider advertises support (RFC 9207) | pass `iss` through |
| SSRF through a malicious issuer or discovery document | netpolicy: https only, no private or metadata addresses (checked after DNS resolution), no redirects, bounded bodies; endpoints must be on the issuer's site | keep `AllowPrivateNetwork` and `AllowCrossSiteEndpoints` off unless needed |
| Key-set load or fetch storms | refetch for an unknown key at most every 10 s; at most 64 keys; 1 MiB bodies | none |
| Open redirect after sign-in | `ReturnTo` is reduced to a local path | redirect only to `Result.ReturnTo` |
| Secrets in logs and errors | errors never carry tokens, codes, state, secrets or response bodies; `Provider` prints without its secret; logging is off unless configured | do not log `Result.IDToken` |
| Account takeover through e-mail | claims carry issuer and subject; `JITRules` requires a verified e-mail whenever `EmailDomains` is set, matches domains with ASCII-only folding (no Unicode look-alikes) and can require it always | link by issuer and subject, never by e-mail |
| Weak authentication context | `Provider.ACRValues` are requested and enforced on every flow | set them only when the provider returns `acr` |
| Flooding the sign-in endpoint | discovery fetches are shared and failures remembered for 10 s; the memory store is capped | rate limit the endpoint that calls `Start`: it needs no authentication, and every call stores a flow |
| Leaked state store | digests, optionally keyed; sealed verifier | restrict access to the table |

Out of scope: provider management, user and session handling, rate limiting
the sign-in endpoints, the userinfo endpoint, token refresh, and verifying
the access token beyond `at_hash`.

Residual risks: the library trusts the provider's identity for the claims it
signs (a compromised provider can sign anything for its own issuer); a
provider that omits `nonce` support cannot be used; and the binding cookie
protects only as well as the browser's cookie handling.
