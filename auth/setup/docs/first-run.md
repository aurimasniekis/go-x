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
administrator, but only when there is no user: check and insert in one
transaction, or with one statement such as
`INSERT ... SELECT ... WHERE NOT EXISTS (SELECT 1 FROM users)`. That atomic
step, not this package, decides between parallel requests.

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

Call `NewToken` once at startup and log the result, or print it on the
console. `ErrDone` means the installation is set up. This package never logs
and never puts the token in an error. The log line is a credential until
setup is done, so anyone who can read the log can claim the installation.

The token lives in memory, as a digest. A restart makes it useless and the
next `NewToken` call makes a new one. For the same reason, run one process
while there is no user: behind a load balancer, a request could reach a
process that does not know the token.

## Serve the endpoints

`GET /setup` answers with `Required`, so that a web UI knows whether to show
the setup form. `POST /setup` takes the token and the administrator's
details and calls `Complete`. The [package example](../example_test.go) has
both.

- Take the token from the request body, not the URL: URLs are logged.
- Limit the size of the body.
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

## The client key

`Complete` throttles wrong tokens per client key. Make the key with
`ratelimit.IPKey`, which groups IPv6 addresses by /64, from the connection's
address. Behind a reverse proxy that address is the proxy's: then use the
client address that your trusted proxy reports, for example through the
client IP middleware of `httpmw`. Never read a forwarding header that the
client can set itself, or every guess gets a fresh key.

The throttle's keys start with `setup:`, so you can pass the `Backoff` you
already use for logins.
