---
title: Hash and verify passwords
weight: 10
summary: "Sign-up, login with a dummy verification for unknown users, rehashing with compare-and-swap, password changes and what to do with each error."
---

A [`Hasher`](../hasher.go) does all the work. Create one per process
(the zero value works) and share it: its concurrency cap only protects the
host when every request goes through the same Hasher.

## Sign-up and password changes

Call `Hash` with the password exactly as the user typed it. It
normalizes it (Unicode NFKC), checks the policy and returns the PHC string
to store:

```go
phc, err := hasher.Hash(ctx, newPassword)
switch {
case errors.Is(err, password.ErrTooShort),
    errors.Is(err, password.ErrTooLong),
    errors.Is(err, password.ErrInvalidCharacters):
    return formError(err.Error()) // e.g. "password: shorter than 12 characters"
case err != nil:
    return err // context ended, or the random source failed
}
```

The policy is deliberately small, following NIST SP 800-63B:

| Rule | Default | Option |
| ---- | ------- | ------ |
| Minimum length, in characters after NFKC | 12 | `WithMinLength` |
| Maximum length, in bytes after NFKC | 1024 | `WithMaxBytes` |
| Maximum raw input before normalization | 4 × maximum | follows `WithMaxBytes` |
| Invalid UTF-8, NUL bytes | rejected | none |
| Composition rules (digits, symbols, ...) | none | none |

Passwords are never truncated: a password over the maximum is an error.
Check new passwords against a breached-password list in the application
if you need that; the module does not.

When a user changes their password, verify the current one first (see
below), then `Hash` the new one and store it unconditionally, ending
the user's other sessions as your session layer allows.

## Login

```go
user, found, err := db.UserByEmail(ctx, email)
if err != nil {
    return err
}
if !found {
    hasher.VerifyDummy(ctx, pw)
    return errBadCredentials
}
ok, needsRehash, err := hasher.Verify(ctx, user.PasswordHash, pw)
if err != nil {
    if errors.Is(err, password.ErrMalformedHash) {
        logger.Error("stored password hash is corrupt", "user", user.ID) // never log pw or the hash
    }
    return errBadCredentials
}
if !ok {
    return errBadCredentials
}
if needsRehash {
    rehash(ctx, user, pw)
}
```

- **Unknown users.** `VerifyDummy` normalizes the password and runs one
  Argon2id computation with the current parameters, just like a failed
  `Verify`. Without it, a login to an unknown account returns in
  microseconds and an attacker can list which accounts exist.
- **Errors.** Treat every error from `Verify` as a failed login, and show
  the user the same message as for a wrong password. The errors never
  contain the password or the stored hash, so they are safe to log.
- **Minimum length.** `Verify` does not check it, so raising the minimum
  does not lock out users with shorter passwords. Ask them to change it
  after login if you want to enforce it.
- **Throttling.** `Verify` does not count failures. Throttle login
  attempts per account and per client address before calling it.

## Rehash with compare-and-swap

`needsRehash` is true when the stored hash was made with other parameters
than the Hasher's current ones, after you raised them (or lowered them).
The password is known at this point, so hash it again and store the new
value. Replace the stored value only if it is still the one you verified:

```go
func rehash(ctx context.Context, user User, pw string) {
    fresh, err := hasher.Hash(ctx, pw)
    if err != nil {
        return // e.g. the password is shorter than a raised minimum: keep the old hash
    }
    // UPDATE users SET password_hash = $3 WHERE id = $1 AND password_hash = $2
    if _, err := db.ReplacePasswordHash(ctx, user.ID, user.PasswordHash, fresh); err != nil {
        logger.Warn("rehash failed", "user", user.ID, "err", err)
    }
}
```

The condition matters: if the user changed their password, or an
administrator reset it, between your read and your write, an unconditional
update would put the old password back. With the condition, the update
changes no row and the newer password stays. A failed rehash is harmless;
the next login tries again.

## Migrating from another scheme

`Verify` returns `ErrUnsupportedHash` for well-formed PHC strings of
other algorithms (`$argon2i$`, `$argon2d$`) or versions, and
`ErrMalformedHash` for anything that is not a PHC string (bcrypt's
`$2b$...`, for example). Check the stored value's prefix yourself, verify
legacy hashes with the old code, and on success store `hasher.Hash(ctx, pw)`
with the same compare-and-swap as above.

### Hashes from go-spaceman

Argon2id hashes written by go-spaceman need no migration: they use the
same PHC layout (`$argon2id$v=19$m=…,t=…,p=…$salt$key`, unpadded standard
base64), a 16-byte salt and a 32-byte key, so `Verify` accepts them as
they are. Its production parameters (64 MiB, 3 passes, 2 lanes) equal
`DefaultParams`, so those hashes verify with `needsRehash` false on a
default `Hasher`. Hashes made with any other parameters, such as a
calibrated number of passes or a smaller memory, verify too and report
`needsRehash` true until the `Hasher` is configured with the same
`WithParams` or the user's next login rehashes them. The tests verify
vectors from go-spaceman's parameter sets.
