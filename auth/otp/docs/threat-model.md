---
title: Threat model
weight: 30
summary: "What auth/otp protects against, what it leaves to the application, and the assumptions behind each choice."
---

This page lists the threats the package is designed against, how each is
handled, and what remains the application's job.

## Assets

- **TOTP secrets**: shared keys; anyone holding one computes valid codes.
- **Recovery codes**: bearer credentials worth one sign-in each.
- **Recovery digest key**: turns stored digests into something an
  attacker can test guesses against.

## Handled by the package

| Threat | Mitigation |
| ------ | ---------- |
| Timing attacks on code comparison | `Verify` and `MatchRecovery` compare with `crypto/subtle`, check every candidate and select the result without branching on secret data. A test counts HMAC computations to prove the window is always fully computed. |
| Replay of an observed TOTP code | `Verify` rejects steps at or before `lastStep` and returns the step to persist. |
| Weak or predictable secrets and codes | `crypto/rand` by default; secrets of 20 bytes (minimum 16 for generation, 10 accepted for verification); recovery codes of 80 bits, mapped from bytes without modulo bias. |
| Empty or truncated secrets accepted by mistake | `Verify` rejects secrets under 10 bytes; `DecodeSecret` rejects empty, truncated and non-base32 input. |
| Offline guessing from a leaked recovery table | `RecoveryHMAC` is keyed and binds the user ID. |
| Secrets in logs | Errors never contain secrets, codes or the input that failed to parse. The package does not log. |
| Resource abuse through long input | `Verify` rejects long codes before any HMAC; `MatchRecovery` rejects input over 64 characters before digesting. |

## Left to the application

- **Sealing secrets at rest** with an AEAD under a key outside the
  database; see [TOTP enrollment and sign-in](totp.md).
- **Atomic updates**: persisting `lastStep` and marking recovery codes used
  with a compare-and-swap, so concurrent requests cannot both succeed.
- **Throttling**: a 6-digit code with a three-step window leaves about one
  chance in 330,000 per guess. Limit failed attempts per account and per
  client, with backoff that survives restarts.
- **Policy**: when a second factor is required, that a password alone
  never replaces it, how enrollment and removal are authorized (recent
  reauthentication), and notifying users of changes.
- **Phishing**: TOTP codes can be relayed by a real-time phishing proxy.
  The package cannot prevent this; phishing-resistant factors such as
  WebAuthn can.
- **Clock accuracy**: the server clock must be correct (NTP). `Skew`
  tolerates small drift; it is not a substitute.

## Algorithm choices

TOTP uses HMAC-SHA-1 because authenticator apps implement it and RFC 6238
names it as the default. SHA-1's collision weakness does not affect
HMAC-SHA-1 as used here. Recovery digests use HMAC-SHA-256.
