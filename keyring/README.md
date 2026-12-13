# keyring

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/keyring.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/keyring)

Versioned AES-256-GCM sealing and HMAC keys separated by purpose: data keys wrapped by a key-encryption key, rotation, retirement and resealing over a pluggable key store.

Use it for secrets the application must read back (TOTP secrets, OAuth
client secrets, upstream refresh tokens) and for keyed lookup digests of
secrets it must only recognize (API tokens, recovery codes). Each purpose
has its own key versions. The data keys live in your database, wrapped by
a key-encryption key (KEK) kept outside it, so a database dump alone
reveals nothing. It uses the standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/keyring@latest
```

## Usage

```go
// A 32-byte KEK from a file only the service can read (mode 0600), or
// from an environment variable with keyring.LoadKEKEnv("APP_KEK").
kekBytes, err := keyring.LoadKEK("/etc/app/kek")
if err != nil {
    return err
}
kek, err := keyring.NewLocalWrapper(kekBytes)
if err != nil {
    return err
}
// store implements keyring.KeyStore over your database.
kr, err := keyring.Load(ctx, store, kek, []keyring.Purpose{"field", "api-token"})
if err != nil {
    return err // ErrWrongWrapper: this KEK did not create these keys
}

// Seal a secret, bound to where it is stored.
aad := keyring.AAD("users", "totp_secret", userID)
sealed, err := kr.Seal("field", aad, secret)
// ... later
secret, err = kr.Open("field", aad, sealed)

// Keyed lookup digests that survive key rotation.
hasher := kr.Hasher("api-token") // has Digest and Digests, like a token Hasher
digest, err := hasher.Digest(rawToken)
```

Create the key file once with `keyring.WriteKEKFile(path, keyring.GenerateKEK())`.
`LoadKEK` refuses a file that group or others can read or that has the wrong
length. `keyring.DevKEKFile` creates a KEK on first use for local development
only; see [Load the key-encryption key](docs/kek.md).

Rotate a purpose with `kr.Rotate(ctx, "field")`, reseal stored values
with `NeedsReseal` and `Reseal`, and `Retire` the old version once
nothing uses it. `keyring.RotateWrapper` moves every key to a new KEK.

## Guides

- [Seal secrets and digest tokens](docs/sealing.md): purposes, additional
  data, MAC lookups and plugging the keyring into other modules.
- [Rotate keys](docs/rotation.md): rotating a purpose, resealing,
  retiring, several processes, and replacing the KEK.
- [Load the key-encryption key](docs/kek.md): key files, environment
  variables, the development key and coming from go-spaceman.
- [Store the keys](docs/storage.md): the `KeyStore` contract, a SQL
  schema and the conformance tests.
- [Threat model](docs/threat-model.md): what the keyring protects against
  and what remains the application's job.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
