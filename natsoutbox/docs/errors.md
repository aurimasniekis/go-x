---
title: Errors and retries
weight: 20
summary: Which publish errors are permanent, what the outbox relay does with them and how to test it.
---

## Classification

| Error | Sentinel | Permanent |
| ----- | -------- | --------- |
| Subject invalid, or not mappable | `ErrInvalidSubject` | yes |
| No ID, or a header NATS cannot carry | `ErrInvalidMessage` | yes |
| Above `max_payload` or the stream's `max_msg_size` | `ErrPayloadTooLarge` | yes |
| No acknowledgement in time | `ErrAckTimeout` | no |
| No stream takes the subject | `jetstream.ErrNoStreamResponse` | no |
| Another stream than `WithStream` names | a `*jetstream.APIError`, or `ErrUnexpectedAck` | no |
| Connection lost or closed, authorization | nats.go errors | no |
| Anything else | | no |

Unknown errors are temporary on purpose: retrying costs time, giving up loses
the message. Permanent errors satisfy both `natsoutbox.IsPermanent` and
`backoff.IsPermanent`.

A custom `SubjectFunc` makes its failure permanent by wrapping
`ErrInvalidSubject`.

## What the outbox relay does

The relay of the outbox module has one rule for every error: retry with
backoff, and dead-letter after `outbox.WithMaxAttempts` (default 50) or
`outbox.WithMaxAge` (default 24 h). It does not yet dead-letter a permanent
error at once. Delivery is in order, so such a message holds back the ones
behind it until it dies.

- Check what can be checked before `Enqueue`: the payload size, and the
  subject with `ValidateSubject`.
- Alert on `Relay.Status`: a growing lag with a `natsoutbox: invalid ...` or
  `payload too large` last error needs a fix, not patience.
- After fixing the cause, `Relay.Requeue` brings dead letters back.

## Test it

```go
js := &natsoutboxtest.JetStream{}
publisher, err := natsoutbox.New(js)

js.SetError(jetstream.ErrNoStreamResponse) // an outage
js.SetError(nil)
js.FailNext(nats.ErrMaxPayload) // one publish fails
js.LoseAcks(1)                  // stored, but the caller sees a timeout
js.Stall(true)                  // block until the ack wait ends
```
