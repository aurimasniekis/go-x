---
title: Run and operate
weight: 2
summary: "Retries, secret rotation, disabled endpoints, failed deliveries, retention and table migrations."
---

## Retries

A delivery is sent up to 10 times, pausing 30 seconds after the first failure
and doubling up to 6 hours, with jitter, so it fails after several hours. Change
this with `WithMaxAttempts` and `WithBackoff`.

`Run` claims a delivery with a lease of the send timeout plus 30 seconds. If
the process dies, another `Run` sends it once the lease has expired; only the
holder of the current lease can record a result. Stopping `Run` returns sends
in progress to pending without using up an attempt.

One endpoint gets at most half of the concurrent sends. With
`WithConcurrency(1)` there is nothing to share, and a slow receiver delays the
others.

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
send is signed with both secrets until it ends, so the receiver can switch at
any time. Use zero when the old secret leaked.

## Disabling and deleting

A disabled endpoint keeps its pending deliveries and gets them when it is
enabled again. Events enqueued while it is disabled are not for it. Deleting
an endpoint deletes its deliveries.

## Network rules

The URL is checked against the policy when it is saved and before each send,
and the resolved address when the connection is made, so a name that later
points inwards is refused. Redirects are not followed and proxy environment
variables are ignored.

## Retention

`Run` deletes deliveries that finished more than 30 days ago
(`WithRetention`), with their attempts, and events left without a delivery.
`Purge` does the same on demand. Pending deliveries are never purged.

## Tables

`Install` creates `webhook_endpoints`, `webhook_events`,
`webhook_deliveries` and `webhook_attempts`. To keep them in your own
migrations, copy `Schema` (or `SchemaFor` for other names) and check the
result with `VerifySchema` (or `Tables.Verify`). Deletes cascade through
foreign keys, which `sqlitedb` enables.
