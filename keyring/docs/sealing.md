---
title: Seal secrets and digest tokens
weight: 10
summary: "Choose purposes, bind sealed values to their row with additional data, store keyed lookup digests, and plug the keyring into modules that define Sealer and Hasher interfaces."
---

A [`Keyring`](../keyring.go) holds the unwrapped keys of every purpose.
Load it once at start-up and share it: it is safe for concurrent use, and
sealing, opening and MACs never touch the store.

```go
kek, err := keyring.NewLocalWrapper(kekBytes)
if err != nil {
    return err
}
kr, err := keyring.Load(ctx, store, kek, []keyring.Purpose{"field", "totp", "api-token"})
```

## Choose purposes

A purpose is a family of keys with its own versions. Give each kind of
secret its own purpose when you may want to rotate it separately or when a
leak of one kind must not affect another. A value sealed or tagged for one
purpose never opens or verifies under another, even with the same version
number.

- Names are 1 to 64 bytes of `a-z`, `0-9`, `.`, `_` and `-`, starting
  with a letter or digit. They are stored with every key: renaming one is
  a migration.
- Purposes listed in `Load` get version 1 on first use. Purposes already in
  the store are loaded whether or not they are listed, so a process that
  only reads can pass none.
- Keep sealing purposes and MAC purposes apart: a sealing purpose is
  rotated with a reseal job, a MAC purpose cannot be (the raw values are
  gone), so its old versions live until the digests expire.

## Seal values the application reads back

`Seal` encrypts with AES-256-GCM under the active version and a random
nonce. The result names the version and is 33 bytes longer than the
plaintext ([`SealOverhead`](../format.go)); store it in a binary column.

Always pass additional data that names where the value is stored. Build it
with `AAD`, which length-prefixes its parts:

```go
aad := keyring.AAD("users", "totp_secret", user.ID)
sealed, err := kr.Seal("totp", aad, secret)
// UPDATE users SET totp_secret = $1 WHERE id = $2

secret, err := kr.Open("totp", aad, row.TOTPSecret)
```

With the row ID in the additional data, an attacker who can write to the
database cannot copy their own sealed secret into a victim's row: `Open`
fails with `ErrDecrypt`. Use a stable ID, not something that changes (a
display name, an email): if it changes, the value no longer opens.

| Error from `Open` | Meaning |
| ----------------- | ------- |
| `ErrDecrypt` | The value, the purpose or the additional data do not match. Treat as tampering. |
| `ErrUnknownVersion` | The version was retired, or another process rotated and this one has not reloaded. |
| `ErrUnknownPurpose` | The purpose has no keys in this keyring. |
| `ErrMalformed` | The bytes are not a sealed value (empty, truncated, wrong column). |

## Digest secrets the application only recognizes

Bearer tokens, recovery codes and one-time links need a lookup key, not
decryption. `MAC` returns a 37-byte HMAC-SHA-256 tag that starts with the
key version; it is deterministic, so it can be a unique index.

```go
digest, err := kr.MAC("api-token", []byte(raw)) // store this, never raw
```

To find a value after a rotation, look it up by every loaded version:

```go
digests, err := kr.MACAll("api-token", []byte(raw)) // active version first
// SELECT ... WHERE digest = ANY($1)
```

`VerifyMAC` checks a tag you already have (for example, an integrity tag
stored next to a record) in constant time under the version it names.

Include anything the digest must be bound to in the data. For recovery
codes, digest the user ID and the code together (for example
`AAD(userID, code)`), so that a code only matches for its user.

## Plug the keyring into other modules

Modules that store secrets define small interfaces where they use them,
so they do not depend on this module. The keyring adapts a purpose to
them:

```go
// A Sealer: Seal(aad, plaintext) and Open(aad, sealed).
sessions := session.NewManager(store, session.WithSealer(kr.Sealer("session")))

// A Hasher: Digest(raw) and Digests(raw), the auth/token interface.
tokens := token.NewManager(format, store, token.WithHasher(kr.Hasher("api-token")))
```

The option names above are illustrative; see the consuming module's
documentation. Digests from `Hasher` are `MAC` tags, so tokens stay
findable across rotations of the purpose.
