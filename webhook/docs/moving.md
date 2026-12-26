---
title: Move from your own webhook code
weight: 3
summary: "Keep existing receivers working: import their secrets, send the same body, name the headers and rotate later."
---

Receivers that already verify `t=<unix seconds>,v1=<hex HMAC-SHA256 of
"<t>.<body>">` do not have to change when the sender moves to this module. Check
the four points below, and compare one request of each sender before you switch.
A receiver that expects another signature format has to change first.

## Secret

Create each endpoint with the secret its receiver already has:

```go
// An empty Secret makes CreateEndpoint generate one, which the receiver does not
// know: it would refuse every request.
if old.Secret == "" {
    return fmt.Errorf("webhook %s has no secret", old.ID)
}
endpoint, _, err := hooks.CreateEndpoint(ctx, q, webhook.EndpointInput{
    URL:    old.URL,
    Events: old.Events,
    Secret: redact.NewSecret(old.Secret),
})
```

It is an opaque string of 16 to 512 bytes, used byte for byte as the HMAC key.
If your code decoded the secret first, from hex or base64, then the key was the
decoded bytes: pass those, `redact.NewSecret(string(key))`. Without `Secret`, or
with an empty one, a new one is made.

Nothing is trimmed: a trailing newline, for example from a secret file, becomes
part of the key. Remove it first if your old code did not sign with it.

## Body

`Event.Data` goes into the module's body, `{"id","type","created_at","data"}`.
To send another envelope, such as CloudEvents, encode it yourself and set
`Event.Body`:

```go
_, err := hooks.Enqueue(ctx, tx, webhook.Event{ID: id, Type: "user.created", Body: body})
```

The body is sent and signed byte for byte. It must be valid JSON of at most
1 MiB, and `Data` must be nil. The module does not look into it: **put the event
ID into the body yourself** and give the same one as `Event.ID`. Receivers drop
repeats by the event ID, and only the body is signed. `Content-Type` is always
`application/json`.

## Headers

| Header | Set with |
| ------ | -------- |
| `X-Webhook-Signature` | `WithSignatureHeader`, the whole name |
| `X-Webhook-Event-Id`, `X-Webhook-Event-Type`, `X-Webhook-Delivery-Id`, `X-Webhook-Attempt` | `WithHeaderPrefix`, the part `X-Webhook-` |

The delivery ID stays the same on every retry.

## Rotation

A request has one `v1` until you rotate a secret with an overlap. Then it has
two, the new secret's first and the old one's last. Receivers that read only the
last `v1` keep working with their old secret, but fail from the moment they
switch to the new one until the overlap ends. Before you rotate, either make sure
that a receiver accepts any matching `v1` (see
[Receive and verify](receiving.md)), or agree on a moment and rotate with a zero
overlap.

`RotateSecret` always makes a new secret. If your old code is in the middle of a
rotation, finish it before you move the endpoint.

## Switching over

Stop the old sender before the new one starts enqueuing, so that no event is
sent by both, and let the old one finish its queue: its pending deliveries are
not imported.
