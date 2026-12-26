---
title: Run and operate
weight: 2
summary: "Retries, secret rotation, disabled endpoints, failed deliveries, retention and table migrations."
---

## Retries

A delivery is sent up to 14 times, pausing 30 seconds after the first failure
and doubling up to 6 hours, with jitter, so it fails after about a day. Change
this with `WithMaxAttempts` and `WithBackoff`.

`Run` claims a delivery with a lease of the send timeout plus 30 seconds. If
the process dies, another `Run` sends it once the lease has expired; only the
holder of the current lease can record a result. Stopping `Run` returns sends
in progress to pending without using up an attempt.

A due time further ahead than the longest pause, written while the clock was
wrong, counts as due.

`Run` is woken by commits of its own process. A commit in another process is
noticed at the next poll, within a minute.

## Slow and dead receivers

`Run` makes up to 8 sends at once (`WithConcurrency`). Endpoints take turns:
a free slot goes to the endpoint with something due that was served longest ago,
and there to its longest-due delivery.

An endpoint is slow when its last send timed out or took a quarter of the send
timeout or more. A slow endpoint gets one send at a time, and all slow endpoints
together at most half of the slots. So the other half stays free for the rest,
however many receivers are dead. A slow endpoint that recovers waits for its turn
among the slow ones and is normal again after one quick answer.

What this does not cover:

- A receiver is known to be dead only when a send to it ends. When many die at
  the same moment, they can hold up the others once, for at most the send
  timeout.
- With `WithConcurrency(1)` there is nothing to share, and a slow receiver
  delays the others.
- The limits hold for each `Run`. Two processes on one database make up to
  twice as many sends, also to one endpoint.

Every `Enqueue` reads the patterns of all enabled endpoints, and every send
looks for the next endpoint among all of them. The number of endpoints is not
limited; limit it yourself if your users create them.

## Failed deliveries

```go
failed, err := hooks.Deliveries(ctx, db.Read(), webhook.DeliveryFilter{State: webhook.StateFailed})
// ... then, for one of them:
attempts, err := hooks.Attempts(ctx, db.Read(), failed[0].ID)
err = db.Tx(ctx, "retry", func(tx *sqlitedb.Tx) error {
    return hooks.Retry(ctx, tx, failed[0].ID)
})
```

The stored error is a short class, such as `status 500`, `timeout` or
`address not allowed`. Response bodies and headers are never kept.

## Rotating a secret

`RotateSecret` returns the new secret. With an overlap, say 24 hours, every
send is signed with both secrets until it ends, the new one first, so the
receiver can switch at any time. Within an hour after that, `Run` deletes the
old secret from the database.

With a zero overlap the new secret replaces the old one at once. Use it when the
old secret leaked. The receiver refuses every request until it has the new
secret; those deliveries are retried as usual.

## Rotating the keyring key

The endpoint secrets are sealed by the `Sealer` given to `New`. Before you
retire an old version of its key, reseal **both** secret columns, or every
secret still sealed with it is lost and every receiver needs a new one. With
`keyring` and `sqlkeystore`:

```go
aad := webhook.SecretAAD // not the default of sqlkeystore.Column
cols := []sqlkeystore.Column{
    {Table: webhook.DefaultEndpointsTable, IDColumn: "id", BlobColumn: "secret", Purpose: "webhook", AAD: aad},
    {Table: webhook.DefaultEndpointsTable, IDColumn: "id", BlobColumn: "previous_secret", Purpose: "webhook", AAD: aad},
}
if _, err := kr.Rotate(ctx, "webhook"); err != nil {
    return err
}
for {
    report, err := sqlkeystore.ResealColumns(ctx, db, kr, cols, 100)
    if err != nil {
        return err
    }
    if report.Done {
        break // now the old version can be retired
    }
}
```

`Purpose` is the one of the sealer, here `kr.Sealer("webhook")`. Add the
other columns sealed for the same purpose before you retire a version. A secret
that cannot be opened fails the send with `secret cannot be opened`; when only
the previous secret of a rotation cannot be opened, the send is signed with the
current one and a warning is logged.

## Disabling and deleting

A disabled endpoint keeps its pending deliveries and gets them when it is
enabled again. Events enqueued while it is disabled are not for it. Deleting
an endpoint deletes its deliveries, and the events that no other endpoint gets.
Give `DeleteEndpoint` a transaction, so that it happens as a whole.

## Network rules

The URL is checked against the policy when it is saved and before each send,
and the resolved address when the connection is made, so a name that later
points inwards is refused. Redirects are not followed and proxy environment
variables are ignored.

## Retention

`Run` deletes deliveries that finished more than 30 days ago
(`WithRetention`), with their attempts, and the events left without a delivery.
`Purge` does the same on demand. Pending deliveries are never purged.

## Tables

`Install` creates `webhook_endpoints`, `webhook_events`,
`webhook_deliveries` and `webhook_attempts`. To keep them in your own
migrations, copy `Schema` (or `SchemaFor` for other names) and check the
result with `VerifySchema` (or `Tables.Verify`). Deletes cascade through
foreign keys, which `sqlitedb` enables.
