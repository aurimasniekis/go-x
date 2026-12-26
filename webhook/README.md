# webhook

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/webhook.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/webhook)

Signed outgoing webhooks on SQLite: endpoints, one delivery per receiver, HMAC signatures with secret rotation, retries and SSRF-safe sending.

Every receiver has its own delivery with its own retry schedule, and receivers
known to be slow or dead share at most half of the concurrent sends, so they do
not hold up the others for long.

## Install

```sh
go get github.com/aurimasniekis/go-x/webhook@latest
```

## Usage

Create the tables once and open a `Hooks` with a sealer for the endpoint
secrets (`keyring.Keyring.Sealer` fits) and a `netpolicy.Policy`. The zero
policy sends over https to public addresses only.

```go
if err := webhook.Install(ctx, db.Write()); err != nil {
    return err
}
hooks, err := webhook.New(db, sealer, netpolicy.Policy{})
if err != nil {
    return err
}
go func() { _ = hooks.Run(ctx) }() // returns when ctx ends

endpoint, secret, err := hooks.CreateEndpoint(ctx, db.Write(), webhook.EndpointInput{
    URL:    "https://example.com/hook",
    Events: []string{"user.*"},
})
// Show secret.Reveal() to the receiver's owner now; it is not readable later.

err = db.Tx(ctx, "create user", func(tx *sqlitedb.Tx) error {
    // ... write the user with tx ...
    _, err := hooks.Enqueue(ctx, tx, webhook.Event{Type: "user.created", Data: user})
    return err
})
```

`sqlitedb` needs a SQLite driver, for example
`import _ "modernc.org/sqlite"`.

## Guides

- [Receive and verify](docs/receiving.md): the request, its signature and what
  a receiver must do.
- [Run and operate](docs/operating.md): retries, rotation, failed deliveries,
  retention, key rotation and migrations.
- [Move from your own webhook code](docs/moving.md): keep the secrets, body and
  headers that receivers already know.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). The default table names, ID
prefixes, sealing context and signature format are stored or relied on by
receivers, and are not meant to change.
