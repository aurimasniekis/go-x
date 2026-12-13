---
title: Threat model
weight: 40
summary: "What the keyring protects against (database leaks, moved or modified ciphertext, wrong or lost keys, leaks through errors) and what remains the application's job."
---

This page states what the module is designed to defend against, and what
it leaves to the application. Read it before relying on it for secrets at
rest.

## Assets and trust

- **The KEK** protects everything. Whoever holds the KEK and a copy of the
  database can open every sealed value. The module never stores it; the
  application loads it from a key file, an environment variable or a
  secret store, or uses a KMS through `KeyWrapper`.
- **Data keys** exist in plaintext only in the memory of a running
  `Keyring`. In the store they are wrapped with AES-256-GCM, bound to
  their purpose and version.
- **The store** is trusted for availability, not for confidentiality or
  integrity: a reader of the database learns nothing, and a writer cannot
  make the keyring accept forged values.

## Protected

**Database leaks.** A dump of the database (or a backup) contains only
wrapped keys, sealed values and MAC tags. Without the KEK, sealed values
cannot be opened, and MAC tags cannot be checked against guessed secrets:
unlike plain SHA-256 digests, keyed tags of short secrets (recovery codes)
cannot be brute-forced offline.

**Moved or modified ciphertext.** AES-256-GCM authenticates every sealed
value together with its purpose, its key version and the caller's
additional data. A value copied to another row (with the row ID in the
additional data), another column or another purpose fails to open, as does
any modified byte. `AAD` length-prefixes its parts, so different splits of
the same bytes cannot collide.

**Key confusion.** Wrapped keys are bound to their purpose and version, so
swapping wrapped keys between rows in the store fails to unwrap. Sealing
and MAC keys are derived separately from each data key with HKDF-SHA-256,
with the purpose in the derivation, so one key never serves two
algorithms or two purposes.

**Wrong or lost keys.** The canary, wrapped next to the keys, makes `Load`
fail with `ErrWrongWrapper` when the configured KEK is not the one that
created the keys, instead of creating new keys that cannot open existing
data. The canary also records which purposes have keys, so a canary
without keys, or one whose purpose lost all its rows (partial restore),
fails with `ErrKeysMissing` for the same reason. A recorded purpose can
never be dropped: deleting its rows makes every `Load` fail, so to retire
a purpose for good, rebuild the store deliberately rather than deleting rows.

**Nonce reuse.** Every seal uses a fresh random 96-bit nonce from
`crypto/rand`. With random nonces, one key should seal at most about 2^32
values; rotate high-volume purposes well before that.

**Timing.** Tag verification uses `hmac.Equal` (constant time). The key
version in a tag or sealed value is public by design.

**Leaks through errors and logs.** Error messages name purposes, versions
and wrapper IDs, never key material, plaintext or additional data. The
module does not log; the audit hook receives no secrets. A
`LocalWrapper` ID is derived from the KEK by HMAC and does not reveal it.

## Not protected (the application's job)

- **A compromised process.** Anyone who can read the memory of a running
  process, or run code in it, can use the keys. Keep the process minimal
  and the KEK file readable only by the service user.
- **The KEK's own safety.** Generate it with `GenerateKEK`, never derive it
  from a password, never commit it, and keep it out of the database and
  its backups. Rotate it with `RotateWrapper` when it may have leaked.
- **Rollback.** A writer to the database can replace a sealed value with an
  older sealed value of the same row (a previous TOTP secret, for example).
  AES-GCM cannot detect this. If it matters, put a version counter of the
  row into the additional data.
- **Availability.** Deleting or corrupting the stored keys makes data
  unreadable. Back up the database; the backups are safe without the KEK.
- **Retired keys in old backups.** `Retire` erases the wrapped key from the
  live store only. Backups taken before still contain it.
- **Choosing what to seal.** Passwords belong in a password hash (see the
  auth/password module), not in a sealed column. Bearer tokens need only a
  MAC digest, not sealing.
- **Plaintext lifetime.** Values returned by `Open` are ordinary byte
  slices; the application decides how long to keep them.

## Cryptographic choices

| Use | Algorithm |
| --- | --------- |
| Sealing | AES-256-GCM, random 96-bit nonce, 128-bit tag |
| Tags | HMAC-SHA-256, 256-bit output |
| Subkeys | HKDF-SHA-256 from a 256-bit data key, per purpose and use |
| Key wrapping (`LocalWrapper`) | AES-256-GCM under the KEK |

All come from the Go standard library, which uses FIPS 140-3 validated
implementations when built in FIPS mode.
