# auth/setup

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/setup.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/setup)

Create the first administrator of a new installation through a one-time
token, so that whoever finds an unconfigured server first cannot take it
over. Wrong tokens are throttled, and of parallel requests only one wins.
Standard library, `apperr` and `ratelimit` only.

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/setup@latest
```

## Usage

Implement `setup.Users` on your user store. `CreateFirst` checks that no
user exists and inserts in one atomic step, and wraps `setup.ErrDone` when
one does.

```go
store := &ratelimit.MemoryStore{}
first, err := setup.New[NewAdmin](users, ratelimit.NewBackoff(store))

// At startup. This package logs nothing: show the token to the operator.
token, err := first.NewToken(ctx)
switch {
case errors.Is(err, setup.ErrDone): // a user exists, nothing to do
case err != nil:
    return err
default:
    // Not a structured log: a redacting logger would hide the token.
    fmt.Fprintln(os.Stderr, "no users yet; finish setup with this token:", token)
}

// GET /setup
required, err := first.Required(ctx)

// POST /setup
err = first.Complete(ctx, ratelimit.IPKey(r.RemoteAddr), body.Token, body.Admin)

// Now and then: a MemoryStore keeps an entry per client until pruned.
store.Prune(time.Now().Add(-ratelimit.DefaultDecay))
```

The [package example](example_test.go) has both handlers.

## Behavior

- **Token**: 32 random bytes. Only its digest is kept, in memory, so a
  restart or `NewToken` makes a new one.
- **One process**: several processes behind one address are not supported;
  a token is only known to the process that made it.
- **Order**: a user exists, then the throttle, then a constant-time
  comparison, then `CreateFirst`.
- **Throttle**: only a wrong token counts, per client key. A refused
  password leaves the token usable; success clears it.
- **Fail closed**: an error of the user store or the throttle store refuses
  the request.
- **Errors**: `ErrDone` (apperr `conflict`), `ErrToken` (`forbidden`) and
  `rate_limited` with `RetryAfter`.

## Guides

- [First-run setup](https://aurimasniekis.github.io/go-x/modules/auth/setup/first-run/):
  the user store, showing the token, the HTTP endpoints and the client key.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
