---
title: Publishing
weight: 10
summary: Connect, map subjects, name the stream and size the deduplication window.
---

## Connect

| You have | Use |
| -------- | --- |
| A server URL, maybe a creds file | `Connect`; call `Close` when done |
| A `*nats.Conn` of your own | `NewFromConn` |
| A JetStream context (domain, API prefix, another account) | `New` |

`Connect` reconnects without limit and fails if the server is unreachable at
start-up. Both are nats.go options, so you can change them:

```go
publisher, err := natsoutbox.Connect(ctx, url,
    natsoutbox.WithCredsFile("app.creds"),
    natsoutbox.WithNATSOptions(
        nats.Name("shop"),
        nats.RetryOnFailedConnect(true),
    ),
)
```

The creds file is read again on every reconnect, so replacing it rotates the
credentials. For credentials that are not in a file use `WithCreds`, and to
change the server or the credentials at run time see
[Following settings](settings.md).

## Subjects

The default subject is `Message.Subject` as it is. `EventSubject("shop")`
builds `evt.shop.<type>.<subject tokens>`:

| `Type` | `Subject` | NATS subject |
| ------ | --------- | ------------ |
| `order.created` | `eu.42` | `evt.shop.order.created.eu.42` |
| `shop.order.created.v1` | `42` | `evt.shop.order.created.42` |
| `order.created` | `a b` | `evt.shop.order.created.a_b` |

Dots in `Type` and `Subject` separate tokens. If a value is one token and may
contain dots (a host name, say), write your own `SubjectFunc` and pass the
value through `SanitizeToken`. Case is kept, and subjects are
case-sensitive. Sanitising can map two values to one token.

Every subject is checked with `ValidateSubject` before it is sent.

## Streams and acknowledgements

The application or its operator creates the stream. With
`WithStream("EVENTS")` a subject that lands in another stream is refused
instead of stored there.

`Publish` returns once the stream acknowledged the message, within
`WithAckWait` (default 5 s). Keep it below the relay's `outbox.WithTimeout`
(default 10 s).

## Deduplication

The relay publishes at least once: after a lost acknowledgement or a crash the
same message is sent again. Its ID goes into `Nats-Msg-Id`, and the stream
drops a repeat that arrives inside its duplicate window (`Duplicates` in the
stream configuration, two minutes by default). A retry can come later than
that: the relay backs off up to five minutes between attempts, and a restart
can take longer. Raise the window to cover your longest outage, and make
consumers idempotent on `Nats-Msg-Id` anyway.

Use IDs that are unique in the stream, not only in one database: the generated
`evt_` ULIDs are.

`WithAckHook` sees every acknowledgement, including `Duplicate`.

## Integration tests

The module's own tests run their servers in process. To check against a disposable one:

```sh
docker run --rm -p 127.0.0.1:4222:4222 nats -js
GOX_NATS_URL=nats://127.0.0.1:4222 go test -tags integration -run Integration ./natsoutbox
```
