---
title: Following settings
weight: 15
summary: Change the server or credentials while the application runs, turn the bus off and show its status.
---

## One publisher for the life of the application

A [`Switch`](../switch.go) is an `outbox.Publisher` whose connection you
replace while it is in use. Give it a function that connects with your
settings:

```go
type Settings struct {
    Enabled bool
    URL     string
    Creds   []byte
}

sw, err := natsoutbox.NewSwitch(func(ctx context.Context, s Settings) (natsoutbox.Conn, error) {
    p, err := natsoutbox.Connect(ctx, s.URL,
        natsoutbox.WithCreds(s.Creds),
        natsoutbox.WithStream("EVENTS"),
    )
    if err != nil {
        return nil, err // not p: a nil *Publisher is not a nil Conn
    }
    return p, nil
})
defer sw.Close()
```

A `Conn` is any `outbox.Publisher` with `Connected` and `Close`, so the same
switch can follow settings of a destination that is not NATS.

## Apply and disable

Call these at start-up and after a change of settings is committed:

```go
if !s.Enabled {
    sw.Disable()
    return nil
}
err := sw.Apply(ctx, s)
```

- `Apply` connects first. Only when that works does it swap, so settings that
  fail leave the old connection in use.
- Publishes running on the old connection finish before it is closed, and
  `Apply` returns after the close: revoke old credentials then. If `ctx` ends
  while it waits, it returns nil and the close happens later.
- Concurrent calls run in order and the last one wins. `Disable` wins over the
  calls made before it.
- Bound the dial with the context you pass. `Connect` gives up when it ends.

## Credentials

`WithCreds` takes the contents of a creds file and keeps them for the life of
the connection; rotate them with another `Apply`. Apply the new ones before
you revoke the old ones. `WithCredsFile` instead reads the file again on
every reconnect.

## Do not run the relay while the bus is disabled

Without a connection `Publish` returns `ErrNotConnected`. It is temporary,
but the outbox relay counts it as an attempt and dead-letters a message after
50 attempts or 24 hours by default. So stop the relay (cancel the context of
`Run`) while the bus is disabled: the messages wait in the outbox. A long
outage of the server can dead-letter messages too; requeue them with the
outbox module once it is back.

## Status

`Status` is cheap and never dials:

| `State` | Meaning |
| ------- | ------- |
| `disabled` | Nothing applied, or `Disable` or `Close` was called |
| `connecting` | The first dial runs, or its connection was never up yet |
| `connected` | The connection is up |
| `disconnected` | The connection was lost, or every apply failed |

`Since` is when the switch first saw the state; it notices a lost or restored
connection when `Status` or `Publish` looks. `LastError` is the latest failed
apply or temporary publish failure, cleared by a successful `Apply` and by
`Disable`.

`LastError`, and the text of the error `Apply` returns, have the user info of
URLs, NKey seeds and everything the [redact](https://pkg.go.dev/github.com/aurimasniekis/go-x/redact)
module recognizes
removed. Register secrets of your own on a redactor and pass it with
`WithRedactor`. The wrapped original error is untouched: do not log it after
unwrapping.
