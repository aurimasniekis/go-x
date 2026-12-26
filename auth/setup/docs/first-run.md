---
title: First-run setup
weight: 10
summary: "Connect the user store, show the token to the operator, serve GET and POST /setup and pick a client key that cannot be forged."
---

A new installation has no user, and whoever reaches it first could claim
it. With this module only someone who can read the token, from the server's
log or wherever you show it, can create the first administrator.

## Connect the user store

`Users` has two methods. `HasUsers` reports whether any user exists,
disabled ones included. `CreateFirst` validates the input and creates the
administrator, but only when there is no user. Your database, not this
package, decides between parallel requests, so it must serialize the check
and the insert. A transaction, or one statement such as
`INSERT ... SELECT ... WHERE NOT EXISTS (SELECT 1 FROM users)`, is not
enough everywhere: at PostgreSQL's default isolation level, READ COMMITTED,
two of them run side by side both find no user and both insert.

- **SQLite** has one writer at a time. Start the transaction with
  `BEGIN IMMEDIATE`, so that it holds the write lock before the check.
- **PostgreSQL**: in one READ COMMITTED transaction, first take a lock, then
  check, then insert. `LOCK TABLE users IN EXCLUSIVE MODE` holds off every
  other write to the table. An advisory lock, such as
  `SELECT pg_advisory_xact_lock(...)` with a key of your choice, holds off
  only code that takes the same lock.
- **PostgreSQL**, without a lock: run the transaction at SERIALIZABLE and
  retry it on a serialization failure, or have it also insert into a one-row
  table with a unique key, and map the unique violation to `setup.ErrDone`.

Every path that can create a user while there is none, such as a command
line tool, must use the same method.

A store that already has such a method needs a small adapter to report
`setup.ErrDone`. For a store that returns its own `ErrUsersExist`:

```go
type firstAdmin struct{ *UserStore } // HasUsers comes from the store

func (f firstAdmin) CreateFirst(ctx context.Context, in NewAdmin) error {
    err := f.UserStore.CreateFirst(ctx, in)
    if errors.Is(err, ErrUsersExist) {
        return fmt.Errorf("%w: %w", setup.ErrDone, err)
    }
    return err
}
```

## Show the token

Call `NewToken` once at startup and show the result to the operator.
`ErrDone` means the installation is set up. This package never logs and
never puts the token in an error.

Print it on standard error, not through your structured logger:

```go
fmt.Fprintln(os.Stderr, "no users yet; finish setup with this token:", token)
```

A redacting logger, such as one using the `redact` module, replaces an
attribute named `token` with a placeholder, and then nobody can finish setup,
also not after a restart. A structured log is also often shipped elsewhere.
The token is a credential until setup is done: anyone who can read where it
is printed, including a collector of the process's output, can claim the
installation.

The token lives in memory, as a digest. A restart makes it useless and the
next `NewToken` call makes a new one. If the random source fails, `NewToken`
returns the error and the previous token stays valid. For the same reason, run one process
while there is no user: behind a load balancer, a request could reach a
process that does not know the token.

## Serve the endpoints

`GET /setup` answers with `Required`, so that a web UI knows whether to show
the setup form. `POST /setup` takes the token and the administrator's
details and calls `Complete`. The [package example](../example_test.go) has
both.

Both endpoints are public: `GET /setup` tells any visitor that the
installation is unclaimed, and so does the status of a `POST` (403 while
setup is open, 409 afterwards). They still cannot claim it without the token.

- Take the token from the request body, not the URL: URLs are logged.
- Limit the size of the body.
- Refuse cross-origin requests, for example with
  `http.CrossOriginProtection`. Without it, any website the operator visits
  can post wrong tokens from their browser and lock their address out.
- Send `Cache-Control: no-store` with `GET /setup`, so that no cache keeps
  answering that setup is open.
- Serve them over TLS, since the request carries the token and a password.

`Complete` returns these errors, which `apperr.WriteProblem` turns into
responses:

| Error | apperr code | Status | Meaning |
| ----- | ----------- | ------ | ------- |
| `setup.ErrDone` | `conflict` | 409 | a user exists |
| `setup.ErrToken` | `forbidden` | 403 | wrong token |
| throttled | `rate_limited` | 429 | wait for `RetryAfter` |
| from `CreateFirst` | its own | its own | such as a refused password; the token still works |
| a store failed | `internal_error` | 500 | refused; try again |

One exception to the last row: when a wrong token cannot be recorded because
the throttle store fails, the request is still refused as `setup.ErrToken`
(403).

## The client key

`Complete` throttles wrong tokens per client key. Make the key with
`ratelimit.IPKey`, which groups IPv6 addresses by /64, from the connection's
address. Behind a reverse proxy that address is the proxy's: then use the
client address that your trusted proxy reports, for example through the
client IP middleware of `httpmw`. Never read a forwarding header that the
client can set itself, or every guess gets a fresh key.

Clients that share a key share the lockout. Behind a proxy, with the
connection's address as the key, every visitor has the proxy's: one stranger
sending wrong tokens then blocks the real operator too, even with the right
token. The same happens behind a shared NAT, and for addresses that `IPKey`
cannot parse, which all get the empty key. To get past it, send the request
from an address with another key, such as from the server itself directly to
the application. A restart clears the block only with an in-memory throttle
store.

The throttle's keys start with `setup:`, so you can pass the `Backoff` you
already use for logins.

A `ratelimit.MemoryStore` keeps an entry for every client that sent a wrong
token, and someone with many addresses can make many. Call its `Prune` now
and then, for example
`store.Prune(time.Now().Add(-ratelimit.DefaultDecay))`. Requests stop adding
entries once a user exists.
