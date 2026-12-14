---
title: Errors
weight: 30
summary: "The shared error vocabulary: sentinels, ProviderError, IsFatal and IsTemporary, and how Resilient reacts to each class."
---

Every provider maps its failures to the same sentinels, so applications
branch with `errors.Is` without knowing the vendor.

| Sentinel | Meaning | Class |
| -------- | ------- | ----- |
| `ErrUnauthorized` | missing or wrong credentials, forbidden | fatal |
| `ErrQuotaExceeded` | quota or credit used up | fatal |
| `ErrInvalidRequest` | the provider rejected the request itself | fatal |
| `ErrRateLimited` | throttled or at capacity | temporary |
| `ErrUnavailable` | unreachable, timed out, 5xx | temporary |
| `ErrSessionEnded` | normal end (time limit, long silence) | not a failure |
| `ErrClosed` | stream method called after Close | caller error |
| `ErrStopped` | a take cut short with Stop | caller action |
| `ErrExhausted` | Resilient ran out of providers | terminal |
| `ErrInvalidOption` | a constructor option is out of range | caller error |

`ProviderError` carries the vendor details (provider name, code, message,
HTTP status). Its `Unwrap` yields the sentinel from `Err`, or the one that
fits `Status`: 401 and 403 unauthorized, 402 quota, 429 rate limited, other
4xx invalid request, 5xx unavailable. It never contains credentials.

`IsFatal(err)` is true for the three fatal sentinels. `IsTemporary(err)` is
true for everything else except nil, `ErrClosed` and context errors: an
error nobody classified, such as a connection reset, is worth another try.

`Resilient` retries temporary errors with backoff, switches provider on
fatal ones, and treats `ErrSessionEnded` as a reconnect-on-next-audio. Wrap
the errors you return from your own providers with `%w` so these checks
keep working through the chain.
