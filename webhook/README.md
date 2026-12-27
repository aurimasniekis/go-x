# webhook

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/webhook.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/webhook)

Signed outgoing webhooks on SQLite: endpoints, one delivery per receiver, HMAC signatures with secret rotation, retries and SSRF-safe sending. An event can be sent to one endpoint for a test,
endpoints can have their own timeout and number of attempts, a hook records
your own change with every attempt, and a purge can be previewed.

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

## One endpoint, limits, hook and preview

```go
// A test event for one endpoint, whatever it subscribes to.
_, err = hooks.Enqueue(ctx, tx, webhook.Event{Type: "webhook.test", EndpointID: endpoint.ID})

// Limits of its own; without them WithTimeout and WithMaxAttempts apply.
timeout, attempts := 30*time.Second, 5
endpoint, err = hooks.UpdateEndpoint(ctx, db.Write(), endpoint.ID,
    webhook.EndpointUpdate{Timeout: &timeout, MaxAttempts: &attempts}, endpoint.Version)

// Your change feed, written in the transaction that records an attempt.
hooks, err = webhook.New(db, sealer, netpolicy.Policy{}, webhook.WithAttemptHook(
    func(ctx context.Context, q webhook.TxQuerier, d webhook.Delivery, a webhook.Attempt) error {
        return feed.Add(ctx, q, "webhook_delivery", d.ID)
    }))

// Network rules from your settings, looked up at each attempt and when an
// endpoint URL is saved, instead of the policy given to New.
hooks, err = webhook.New(db, sealer, netpolicy.Policy{}, webhook.WithNetworkPolicy(
    func(ctx context.Context) (netpolicy.Policy, error) {
        return settings.NetworkPolicy(ctx, db.Read())
    }))

// What Purge would remove, then remove it.
deliveries, bytes, err := hooks.PurgePreview(ctx, before)
removed, err := hooks.Purge(ctx, before)
```

`feed` and `settings` stand for your own code.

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
