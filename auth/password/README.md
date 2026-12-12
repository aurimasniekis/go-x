# auth/password

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/password.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/password)

Argon2id password hashing in PHC format: normalization, length bounds, rehash detection, timing-equalizing dummy verification and a concurrency cap.

`password.Hasher` turns a new password into a PHC string such as
`$argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>` and checks login attempts
against it. It normalizes passwords to Unicode NFKC, rejects (never
truncates) passwords over 1024 bytes, requires 12 characters for new
passwords, compares in constant time, tells you when a stored hash was
made with older parameters, and caps how many memory-hard hashes run at
once.

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/password@latest
```

## Usage

The zero `Hasher` is ready to use with the defaults: 64 MiB, 3 passes,
2 lanes, at most 2 hashes at a time. Share one per process.

```go
var hasher password.Hasher

// Sign-up: Hash checks the policy and returns the string to store.
phc, err := hasher.Hash(ctx, form.Password)
if errors.Is(err, password.ErrTooShort) || errors.Is(err, password.ErrTooLong) ||
    errors.Is(err, password.ErrInvalidCharacters) {
    return showFormError(err) // the message names the limit, never the password
}

// Login.
user, found, err := db.UserByEmail(ctx, email)
if !found {
    hasher.VerifyDummy(ctx, form.Password) // same cost as a wrong password
    return errBadCredentials
}
ok, needsRehash, err := hasher.Verify(ctx, user.PasswordHash, form.Password)
if err != nil || !ok {
    return errBadCredentials // treat every error as a failed login
}
if needsRehash {
    if fresh, err := hasher.Hash(ctx, form.Password); err == nil {
        // Replace only if unchanged since we read it (compare-and-swap).
        _ = db.ReplacePasswordHash(ctx, user.ID, user.PasswordHash, fresh)
    }
}
```

Configure with options when the defaults do not fit:

```go
hasher, err := password.New(
    password.WithParams(password.OWASPMinimumParams()), // 46 MiB, t=1, p=1 for small hosts
    password.WithConcurrency(1),
    password.WithMinLength(15),
)
```

`password.Calibrate` raises the number of passes to fit a time budget on
the current machine.

## Guides

- [Hash and verify passwords](docs/login.md): sign-up, login, unknown
  users, rehashing with compare-and-swap, password changes and errors.
- [Choose parameters](docs/parameters.md): the defaults, the low-memory
  preset, memory budgets, calibration and changing parameters safely.
- [Threat model](docs/threat-model.md): what the module protects against
  and what the application must still do.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
