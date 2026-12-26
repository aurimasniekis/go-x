---
title: Receive and verify
weight: 1
summary: "The request a receiver gets, how to check its signature and how to answer."
---

## The request

A delivery is a `POST` with a JSON body:

```json
{"id":"whv_01k0000000000000000000000","type":"user.created","created_at":"2026-01-02T03:04:05.000Z","data":{"name":"alice"}}
```

| Header | Value |
| ------ | ----- |
| `X-Webhook-Signature` | `t=<unix seconds>,v1=<hex>` |
| `X-Webhook-Id` | The event ID, the same as `id` in the body |
| `X-Webhook-Event` | The event type |
| `X-Webhook-Delivery` | The delivery ID |
| `X-Webhook-Attempt` | 1 for the first send |

The sender can rename them with `WithSignatureHeader` and
`WithHeaderPrefix`. Only the body is signed, so act on the body, not on the
other headers.

## The signature

`v1` is the hex HMAC-SHA256 of the value of `t`, a dot and the raw body. The
key is the secret string exactly as it was given to you (64 hex characters; do
not decode it). While a secret is being rotated there are two `v1` values, one
per secret; accept the request when either matches.

Receivers written in Go call [`Verify`](../sign.go) on the raw body, before
parsing it:

```go
func handle(w http.ResponseWriter, r *http.Request) {
    body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
    if err != nil {
        w.WriteHeader(http.StatusBadRequest)
        return
    }
    err = webhook.Verify(secret, r.Header.Get("X-Webhook-Signature"), body, time.Now(), 0)
    if err != nil {
        w.WriteHeader(http.StatusUnauthorized)
        return
    }
    // Skip an event ID that was handled already, then act.
    w.WriteHeader(http.StatusNoContent)
}
```

Other languages compute the same HMAC, compare it in constant time and refuse
a `t` more than a few minutes from now.

## What to answer

| Answer | Effect |
| ------ | ------ |
| 2xx | Delivered |
| 410 Gone | Failed for good |
| Anything else, redirects included | Sent again later |

A `Retry-After` header, in seconds or as a date, delays the next send, up to
the sender's longest pause. Answer within the sender's timeout (10 seconds by
default): queue slow work and answer first.

## Repeats and order

Delivery is **at least once and unordered**. The same event can arrive twice,
for example when your answer was lost, and a retried event can arrive after
newer ones. Remember the `id` of handled events and ignore repeats.
