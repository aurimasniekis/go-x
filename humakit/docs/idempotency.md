---
title: Idempotency
weight: 30
summary: Replay the result of a repeated Idempotency-Key request over a store.
---


Embed `humakit.IdempotencyKeyInput` in the input of an operation that creates
something, and wrap the work:

```go
store, _ := humakit.NewMemoryIdempotencyStore() // or your own IdempotencyStore
ix := &humakit.Idempotency{Store: store}

out, replayed, err := humakit.Idempotent(ctx, ix, principalID+":create-order", in.Key, in.Body,
    func() (*Order, error) { return createOrder(ctx, in.Body) })
```

- `scope` separates callers and operations; the same key in another scope is a
  different key.
- An empty key runs the function and stores nothing. A key that is not 8 to
  128 printable ASCII characters is a 422.
- A repeat of the same request (equal JSON encoding) returns the stored result
  and `replayed == true`; set a response header such as `Idempotent-Replayed`
  from it. The same key with a different request is a 409 `conflict`.
- Errors from the function are not stored, so the client may retry. A store
  failure after the function succeeded does not fail the request.
- Requests with the same key run one at a time inside one `Idempotency`. With
  several processes, use a store that makes `Get`/`Put` safe across them
  and guard concurrent first attempts yourself (for example a unique index).

## Stores

`IdempotencyStore` has two methods, `Get` and `Put`, over fixed-length keys.
How long records live is the store's decision.
`MemoryIdempotencyStore` keeps them 24 hours (`WithIdempotencyTTL`), takes its
clock from `WithClock`, and is for tests and single-process servers.
