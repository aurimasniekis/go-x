---
title: Recovery codes
weight: 20
summary: "Generate recovery codes, store keyed digests that include the user ID, redeem a code in constant time and mark it used exactly once."
---

Recovery codes let a user sign in when they lose their authenticator. Each
code works once. The package generates them, normalizes what users type
and matches it against stored digests; your application stores those
digests and marks codes used.

## Generate and store

```go
codes, err := otp.RecoveryCodes{}.Generate(nil)
if err != nil {
    return err
}

// Build the digest function once per user; see "Construct at startup" below.
digest := otp.RecoveryHMAC(recoveryKey, user.ID)
for _, c := range codes {
    insertRecoveryCode(ctx, user.ID, digest(otp.NormalizeRecovery(c)))
}

showOnce(codes)
```

The zero `RecoveryCodes` makes 10 codes of 16 symbols from Crockford's
lower-case base32 (digits and letters without `i`, `l`, `o`, `u`): 80
random bits each, shown as `7k3m-q9xd-2fha-8wzn`. Generating a new set
should replace the old one in the same transaction.

Show the codes once and never store them in plain text. Store only the
digest of each normalized code.

## Why a keyed digest

An unkeyed hash such as SHA-256 of an 80-bit code is hard to reverse, but
anyone who copies the table can test guesses offline, and the same code
gives the same hash for every user. `RecoveryHMAC(key, userID)` uses
HMAC-SHA-256 under a key kept outside the database and includes the user
ID, so a leaked table is useless without the key and a digest cannot be
moved to another account. The exact construction is HMAC-SHA-256(key,
len(userID) as 8 bytes big-endian || userID || normalized code), so
other implementations can reproduce it.

## Construct at startup

`RecoveryHMAC` panics when the key is shorter than 16 bytes. Load the key
and check it when the application starts (for example by calling
`otp.RecoveryHMAC(key, "")` once), so a bad configuration fails at boot and
not on the first user's request. Then keep the key in memory and call
`RecoveryHMAC(key, userID)` per request; it is cheap.

Keep the key stable: changing it invalidates every stored digest. To
rotate, keep the old key for matching existing codes until users have
regenerated them, or store a key version next to each digest. Any
function `func(norm string) []byte` works as a digest if you need another
scheme.

## Redeem

```go
rows := loadUnusedRecoveryCodes(ctx, user.ID) // ids and digests
stored := make([][]byte, len(rows))
for i, r := range rows {
    stored[i] = r.Digest
}

i, ok := otp.MatchRecovery(digest, typed, stored)
if !ok {
    return errInvalidCode // count the failure for throttling
}

res, err := db.ExecContext(ctx,
    `UPDATE recovery_codes SET used_at = now() WHERE id = $1 AND used_at IS NULL`,
    rows[i].ID)
// 0 rows affected: a concurrent request used it first; reject.
```

`MatchRecovery` normalizes the input (spaces, tabs, line breaks and hyphens dropped, case
lowered, `o` read as `0` and `i`, `l` as `1`), digests it once and
compares it with every stored digest in constant time without stopping
early. Nil or empty entries never match, so you can also pass blanked
slots for used codes. Input that normalizes to nothing or to more than
64 characters is rejected without calling the digest.

After a recovery code is used, tell the user how many remain and suggest
enrolling a new authenticator.
