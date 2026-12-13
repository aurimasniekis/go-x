---
title: TOTP enrollment and sign-in
weight: 10
summary: "Enroll an authenticator app, store and seal the secret, verify codes with the replay guard and update the last used step atomically."
---

A TOTP factor has two phases: enrollment, where the user's authenticator
app learns a secret, and sign-in, where the user proves they hold it. The
package computes and checks codes; your application stores the state.

## What to store

| Column | Contents | Notes |
| ------ | -------- | ----- |
| `totp_secret` | the sealed secret | never the plain bytes; see below |
| `totp_last_step` | the last step redeemed, 0 before first use | the replay guard |
| `totp_enabled_at` | when enrollment was confirmed | NULL while pending |

## Seal the secret

A TOTP secret is a shared key: whoever reads it computes valid codes
forever. Encrypt it before storing it, with an AEAD such as AES-256-GCM
under a key kept outside the database (a key file, a KMS or a secrets
manager). Use the user ID as additional data, so a sealed secret copied
to another row fails to open. Never log the secret, the provisioning URI
or the manual-entry text.

## Enroll

1. Generate a secret with `TOTP.NewSecret(nil)` (20 bytes from
   `crypto/rand`).
2. Keep it as a pending enrollment, sealed, with a short expiry (for
   example 15 minutes), tied to the signed-in session.
3. Show `TOTP.URI(secret, issuer, account)` as a QR code and
   `EncodeSecret(secret)` for manual entry. Use your service's name as
   issuer and something the user recognizes, like their email, as account.
   Neither may contain a colon.
4. Ask for the current code and check it with `Verify(secret, code, now,
   0)`. Only then store the secret, the returned step as
   `totp_last_step`, and mark the factor enabled.

The confirmation step proves the app computes the same codes (clock,
digits and period agree) before the user depends on it.

## Sign in

```go
var totp otp.TOTP

step, ok := totp.Verify(secret, code, time.Now(), user.TOTPLastStep)
if !ok {
    return errInvalidCode // count the failure for throttling
}

res, err := db.ExecContext(ctx,
    `UPDATE users SET totp_last_step = $1 WHERE id = $2 AND totp_last_step = $3`,
    step, user.ID, user.TOTPLastStep)
if err != nil {
    return err
}
if n, _ := res.RowsAffected(); n == 0 {
    return errInvalidCode // a concurrent request used a code first
}
```

The conditional update is the important part. `Verify` rejects any step
at or before `lastStep`, but two requests carrying the same code can both
read the old value and both pass. Updating only if the stored value is
still the one you passed lets exactly one of them win. Because steps only
move forward, a code from step `n` also rules out every older code.

## Settings

The zero `TOTP` matches what authenticator apps assume. Change settings
only if you control the apps, and include them in the URI (`URI` always
does):

| Field | Zero value | Allowed |
| ----- | ---------- | ------- |
| `Digits` | 6 | 6 to 8 |
| `Period` | 30 s | whole seconds |
| `Skew` | 1 step each side | negative for none; keep it at 1 or below |
| `SecretSize` | 20 bytes | at least 16 |

Each extra step of skew adds two more codes that are accepted at any moment.
The default window of three codes (±1) triples an attacker's chance per
guess compared with checking the current step only (±0, one code); ±2
makes it five times. Skew above `otp.MaxSkew` (3) panics. Throttle failed
attempts per account: with the default window an unthrottled attacker needs
about 330,000 guesses on average to hit one of three of the 1,000,000
six-digit codes.

## Importing existing secrets

`DecodeSecret` reads base32 as people type it (lower case, spaces,
hyphens, padding) and returns `ErrInvalidSecret` otherwise. `Verify`
accepts secrets of 10 bytes or more, so secrets from older systems keep
working; new ones are 20 bytes. Accepting 80-bit secrets deliberately
deviates from RFC 4226 requirement R6 (at least 128 bits); the package
never generates one, and you can reject short secrets at import time if
you do not need to support old authenticators.
