# natsoutbox

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/natsoutbox.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/natsoutbox)

NATS JetStream publisher for the outbox relay: subject mapping, message-ID
deduplication, checked publish acks, error classification and a test fake.

It implements the `Publisher` of the
[outbox](https://pkg.go.dev/github.com/aurimasniekis/go-x/outbox) module, so
messages recorded in your SQL transaction reach a NATS JetStream event bus at
least once, and the stream drops the repeats.

## Install

```sh
go get github.com/aurimasniekis/go-x/natsoutbox@latest
```

## Usage

```go
subject, err := natsoutbox.EventSubject("shop") // evt.shop.<type>.<subject tokens>
publisher, err := natsoutbox.Connect(ctx, "tls://nats.example.com:4222",
    natsoutbox.WithCredsFile("app.creds"),
    natsoutbox.WithSubject(subject),
    natsoutbox.WithStream("EVENTS"),
)
defer publisher.Close()

relay, err := outbox.NewRelay(db, publisher)
go relay.Run(ctx)

// In the business transaction:
_, err = outbox.Enqueue(ctx, tx, outbox.Message{
    Type:    "order.created",
    Subject: orderID, // the subject's last tokens
    Payload: payload,
}, outbox.WithRelay(relay))
```

The stream must exist: the publisher creates none. To control the connection
yourself, use `natsoutbox.NewFromConn(nc)`, or `natsoutbox.New(js)` with a
`jetstream.JetStream`.

| Outbox message | NATS message |
| -------------- | ------------ |
| `ID` | `Nats-Msg-Id` header, the stream's deduplication key |
| `Subject`, `Type` | subject, through the `SubjectFunc` (default: `Subject` as is) |
| `Headers` | headers |
| `Payload` | body |

## Errors

`IsPermanent(err)` is true for an invalid subject or header and for a payload
above the server's or stream's limit. Everything else (ack timeout, no stream,
no responders, lost connection, authorization) is temporary. The outbox relay
currently treats both alike: it backs off and dead-letters at its attempt or
age limit, and a failing message holds back the ones behind it until then. See
[Errors and retries](docs/errors.md).

## Testing

Package `natsoutboxtest` has an in-memory `JetStream` that deduplicates like
a stream and fails on demand:

```go
js := &natsoutboxtest.JetStream{}
publisher, err := natsoutbox.New(js)
```

## Guides

- [Publishing](docs/publishing.md): connections, subjects, streams and
  deduplication.
- [Errors and retries](docs/errors.md): what is permanent, what the relay does
  and how to test it.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
