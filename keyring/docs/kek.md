---
title: Load the key-encryption key
weight: 15
summary: "Create and load the KEK from a private file or an environment variable, the development key helper, and how the format relates to go-spaceman's keyring."
---

The key-encryption key (KEK) is 32 random bytes that wrap every data key.
It must live outside the database. The module reads it from a file or an
environment variable, as base64 text, and hands the bytes to
[`NewLocalWrapper`](../wrapper.go).

## Create the file

```go
err := keyring.WriteKEKFile("/etc/app/kek", keyring.GenerateKEK())
```

`WriteKEKFile` writes base64 and a newline with mode 0600. It never
overwrites a file (`errors.Is(err, fs.ErrExist)`), so a KEK in use cannot be
replaced by mistake, and the file appears complete or not at all. It does
not create parent directories. Back the file up separately from the
database: without the KEK every sealed value is lost.

## Load it

```go
kek, err := keyring.LoadKEK("/etc/app/kek")
if err != nil {
    return err
}
w, err := keyring.NewLocalWrapper(kek)
```

`LoadKEK` fails with:

| Problem | Error |
| ------- | ----- |
| group or others have any access (mode & 0077), another owner, not a regular file, over 1 KiB, unreadable | `ErrKEKFile` |
| file missing | `ErrKEKFile` and `fs.ErrNotExist` |
| not base64, not 32 bytes, all zero | `ErrInvalidKEK` |

A file owned by neither the current user nor root is refused as well, and a
FIFO or device is refused without being opened. The mode and owner checks are
Unix-only: Windows reports every file as 0666, so there they are skipped and
access control lists are not checked; protect the file by other means.
Symbolic links are followed and the target's mode is checked. The error
names the path, never the contents.

## Environment variable

`keyring.LoadKEKEnv("APP_KEK")` reads the same base64 text from the
environment. An unset or empty variable is `ErrKEKNotSet`; a malformed
value is `ErrInvalidKEK`. Prefer a file: environment variables are
inherited by child processes and show up in crash dumps and process
inspection tools.

## Development key

`keyring.DevKEKFile(path)` loads the file, or creates it (and its directory,
mode 0700) with a random KEK when it does not exist. Several callers or
processes that start together end up with the same key. Use it only for
local development and tests: the key sits beside the data it protects, and
a program that falls back to it silently in production turns a missing
secret into data that is readable by anyone with the data directory. In
production call `LoadKEK` or `LoadKEKEnv`, which fail when the key is
missing.

## Coming from go-spaceman

go-spaceman's `internal/keyring` is **not** byte-compatible with this
module, so its data cannot be read directly. Only the outer layout of a
sealed value is shared (format byte `0x01`, 4-byte big-endian key version,
12-byte nonce, ciphertext and tag). These differ:

| Item | go-spaceman | this module |
| ---- | ----------- | ----------- |
| Seal key | the data key itself | HKDF-SHA-256 per purpose |
| Seal and wrap AAD | `spaceman/seal/v1\|...`, `spaceman/keyring/v1\|purpose\|version` | `go-x/keyring/v1/seal/...`, `go-x/keyring/v1/wrap/...` |
| Wrapped key | nonce and ciphertext | format byte, nonce and ciphertext |
| MAC | HMAC of the raw key, 32 bytes | HMAC of a derived key with a 5-byte header |
| Canary | a sealed row in the `settings` table | a wrapped value in the `KeyStore` |
| Purposes | fixed set | any valid name |

Moving over takes a migration: rewrap each data key into a `KeyStore`,
then open every sealed column with the old code and reseal it with
[`Keyring.Seal`](../keyring.go). MACs cannot be converted and need a
verification window.

go-spaceman's `KeyWrapper` has `Wrap(plaintext, aad)` and
`Unwrap(wrapped, aad)` without a context. To use such a wrapper here, adapt
it by ignoring the context:

```go
type adapter struct{ old interface {
    ID() string
    Wrap(plaintext, aad []byte) ([]byte, error)
    Unwrap(wrapped, aad []byte) ([]byte, error)
} }

func (a adapter) ID() string { return a.old.ID() }
func (a adapter) Wrap(_ context.Context, key, aad []byte) ([]byte, error) {
    return a.old.Wrap(key, aad)
}
func (a adapter) Unwrap(_ context.Context, w, aad []byte) ([]byte, error) {
    out, err := a.old.Unwrap(w, aad)
    if err != nil {
        // Assumes any Unwrap error is an authentication failure; map only
        // those if the old wrapper can fail otherwise.
        return nil, fmt.Errorf("%w: %v", keyring.ErrDecrypt, err)
    }
    return out, nil
}
```

The adapter maps the failure to `keyring.ErrDecrypt` so that a wrong KEK is
reported as `ErrWrongWrapper`.
