# auth/otp

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/otp.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/otp)

One-time second-factor codes: RFC 6238 TOTP (the codes of authenticator
apps) with a replay guard and `otpauth://` provisioning URIs, and
single-use recovery codes matched against keyed digests in constant time.
Standard library only.

The module is the cryptographic core. Enrollment state, storage, sealing
secrets at rest and deciding when a second factor is required stay in
your application; the guides show how.

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/otp@latest
```

## Usage

Enroll: generate a secret, show it as a QR code and for manual entry, and
turn the factor on once the user enters a first valid code.

```go
var totp otp.TOTP // zero value: 6 digits, 30 s period, ±1 step, SHA-1

secret, err := totp.NewSecret(nil) // 20 bytes from crypto/rand
uri, err := totp.URI(secret, "Example", "alice@example.com")
manual := otp.EncodeSecret(secret) // "MFXCAZLY..."
```

Sign in: verify against the last step the user redeemed and store the
returned step atomically. That makes every code single-use.

```go
step, ok := totp.Verify(secret, code, time.Now(), user.LastStep)
if !ok {
    return errBadCode
}
// UPDATE users SET totp_last_step = step
//  WHERE id = ? AND totp_last_step = user.LastStep  -- 0 rows: replay
```

Recovery codes: show them once and store only keyed digests:

```go
codes, err := otp.RecoveryCodes{}.Generate(nil) // 10 × "7k3m-q9xd-2fha-8wzn"
digest := otp.RecoveryHMAC(key, userID)
for _, c := range codes {
    stored = append(stored, digest(otp.NormalizeRecovery(c)))
}

i, ok := otp.MatchRecovery(digest, typed, stored) // then mark stored[i] used

// After a key rotation, match under the current and older keys; key is the
// index of the matching digest function (> 0: re-digest under the current key).
i, key, ok := otp.MatchRecoveryAny([]func(string) []byte{digest, oldDigest}, typed, stored)
```

## Behavior

- **TOTP**: HMAC-SHA-1, 6 to 8 digits, a whole-second period. `Verify`
  accepts `Skew` steps on each side, ignores spaces in the code, rejects
  steps at or before `lastStep` and secrets under 10 bytes, and checks
  every step of the window in constant time.
- **Secrets**: `NewSecret` makes 20 random bytes by default (at least 16).
  `EncodeSecret` is unpadded upper-case base32; `DecodeSecret` also takes
  lower case, spaces, hyphens and padding, and its errors never include
  the input.
- **Recovery codes**: 16 symbols of Crockford's lower-case base32 (80 bits)
  in groups of four. `NormalizeRecovery` drops spaces, tabs, line breaks and hyphens, lowers
  case and reads `o` as `0`, `i` and `l` as `1`. `MatchRecovery` digests
  once and compares with every stored digest without stopping early.
  `MatchRecoveryAny` does the same under several rotated keys and reports
  which key matched.
- **Panics**: only for invalid settings (`Digits: 5`, a sub-second
  `Period`, `SecretSize` under 16, recovery `Length` outside 16 to 64,
  a `RecoveryHMAC` key under 16 bytes).

## Guides

- [TOTP enrollment and sign-in](https://aurimasniekis.github.io/go-x/modules/auth/otp/totp/)
- [Recovery codes](https://aurimasniekis.github.io/go-x/modules/auth/otp/recovery-codes/)
- [Threat model](https://aurimasniekis.github.io/go-x/modules/auth/otp/threat-model/)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
