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

- A receiver is known to be slow or dead only when a send to it ends. Until then
  it takes a slot like any other, for up to the send timeout, and a healthy
  endpoint can wait behind every such endpoint served before it: roughly their
  number divided by the concurrency, times the send timeout. With 60 receivers
  that just died, 8 slots and a 10 second timeout, that is up to about a minute.
  A receiver that answers quickly now and then counts as normal again each time,
  so with such receivers the delay comes back.
- A receiver that works, but takes a quarter of the send timeout or more (2.5
  seconds by default), is slow too. It gets one send at a time and shares the
  slow half of the slots with the dead ones, so its backlog can grow while others
  are dead. [Ask receivers](receiving.md) to answer faster. A longer
  `WithTimeout` raises the limit, but dead receivers then hold their slots
  longer.
- With `WithConcurrency(1)` there is nothing to share, and a slow receiver
  delays the others.
- The limits hold for each `Run`. Two processes on one database make up to
  twice as many sends, also to one endpoint.

Every `Enqueue` reads the patterns of all enabled endpoints, and every send
looks for the next endpoint among all of them. The number of endpoints is not
limited; limit it yourself if your users create them.

Giving an endpoint a new URL forgets that it was slow.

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
`keyring` and `sqlkeystore`, describe the columns, in this order (a rotation of
an endpoint secret moves a value from the first to the second):

```go
aad := webhook.SecretAAD // not the default of sqlkeystore.Column
cols := []sqlkeystore.Column{
    {Table: webhook.DefaultEndpointsTable, IDColumn: "id", BlobColumn: "secret", Purpose: "webhook", AAD: aad},
    {Table: webhook.DefaultEndpointsTable, IDColumn: "id", BlobColumn: "previous_secret", Purpose: "webhook", AAD: aad},
}
```

`Purpose` is the one of the sealer, here `kr.Sealer("webhook")`. Add every other
column sealed for the same purpose. Then take these steps in order.
[Rotate keys](../../keyring/docs/rotation.md) in the keyring module explains the
rules behind them.

**1. Rotate**, in one process:

```go
version, err := kr.Rotate(ctx, "webhook")
```

**2. Reload every process** that uses the database, before you reseal anything:

```go
err := kr.Reload(ctx)
```

A process that has not reloaded cannot open a resealed secret, so its sends fail
with `secret cannot be opened` and use up attempts. It also still seals the
secrets of new and rotated endpoints with the old version. Do this right after
the rotation: until then it cannot open what the rotating process seals either.

**3. Wait** until every transaction, and every `CreateEndpoint` and
`RotateSecret` call, that began before its process reloaded has ended. One of
them may have sealed with the old version and not committed yet.

**4. Reseal** both columns until `Done`:

```go
for {
    report, err := sqlkeystore.ResealColumns(ctx, db, kr, cols, 100)
    if err != nil {
        return err
    }
    if report.Done {
        break
    }
}
```

**5. Check once more** that no value needs an old version:

```go
usage, err := sqlkeystore.VersionsInUse(ctx, db, cols)
if err != nil {
    return err
}
for _, u := range usage {
    if u.Version < version {
        return fmt.Errorf("%d values still use version %d", u.Count, u.Version)
    }
}
```

**6. Retire** the old version:

```go
err = kr.Retire(ctx, "webhook", version-1)
```

A secret that cannot be opened fails the send with `secret cannot be opened`;
when only the previous secret of a rotation cannot be opened, the send is signed
with the current one and a warning is logged.

## Disabling and deleting

A disabled endpoint keeps its pending deliveries and gets them when it is
enabled again. Events enqueued while it is disabled are not for it. Deleting
an endpoint deletes its deliveries, and the events that no other endpoint gets.

`DeleteEndpoint` takes a transaction, so that it happens as a whole:

```go
err := db.Tx(ctx, "delete endpoint", func(tx *sqlitedb.Tx) error {
    return hooks.DeleteEndpoint(ctx, tx, endpoint.ID)
})
```

It holds the write lock while it runs, and every other write waits. That grows
with the number of deliveries of the endpoint: expect seconds for hundreds of
thousands.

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
