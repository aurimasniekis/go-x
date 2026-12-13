---
title: State storage and sealing
weight: 20
summary: "Implement StateStore over a database, seal the PKCE verifier with a Sealer (for example from the keyring module), and check the store with oidctest."
---

Pending flows live in a `StateStore` between `Start` and `Callback`.

## The contract

```go
type StateStore interface {
    Put(ctx context.Context, st FlowState) error
    Take(ctx context.Context, stateDigest []byte) (FlowState, error)
}
```

- `Put` stores the record under `StateDigest` and fails if it exists. It may
  delete records whose `ExpiresAt` has passed.
- `Take` deletes and returns the record in one atomic step (for SQL:
  `DELETE ... WHERE state_digest = $1 RETURNING ...`), so of any number of
  concurrent callbacks exactly one wins. For an unknown or taken digest it
  returns an error wrapping `oidc.ErrStateNotFound`. It does not check
  expiry: the client does.
- Keep copies of byte slices; honour context cancellation.

A table with the digest as primary key, the other fields as columns and an
index on `expires_at` for a periodic purge is enough. Run the shared checks:

```go
func TestStore(t *testing.T) {
    oidctest.RunStateStore(t, func(t *testing.T) oidc.StateStore { return newTestStore(t) })
}
```

`oidc.NewMemoryStore` implements the contract for one process.

## What the store holds

The state, nonce and binding are stored only as digests: SHA-256 over the
namespace, a purpose label and the value, or HMAC-SHA-256 with
`WithDigestKey`. The PKCE verifier is stored sealed. Without `WithSealer` it
is stored as it is, which is acceptable only for an in-memory store. The
in-memory store is bounded: it holds 10000 flows by default (`WithMemoryStoreLimit`),
sweeps expired ones at most once a minute and returns `ErrStoreFull` beyond
the limit. Call `MemoryStore.Purge(now)` from a periodic job to drop expired
flows without waiting for the next `Put`; with a database store, delete rows
past `ExpiresAt` the same way.

### The limit is global

`Client.Start` needs no session, so anyone can park flows. A limiter keyed per
/64 does not protect the global limit: with a bucket of 5/s and burst 20, 500
addresses of one /48 (65536 /64s are available there) park 10000 flows and
every sign-in then fails with `ErrStoreFull` for up to the flow TTL (5 minutes
by default), repeatedly. Mitigate it in the handler that calls `Start`:

- key the limiter by a wider prefix, `ratelimit.IPKeyMask(ip, 24, 48)`, so one
  /48 gets one burst;
- add a ceiling over all sources (`ratelimit.WithCeiling`) sized well below
  the store limit;
- size `WithMemoryStoreLimit` for the peak of real sign-ins plus that ceiling,
  and run `Purge` periodically.

## Sealing the verifier

`Sealer` is two methods, `Seal(aad, plaintext)` and `Open(aad, ciphertext)`;
the client passes an AAD that binds the ciphertext to the provider and the
state, so a record cannot be replayed under another state. Any AES-256-GCM
implementation works. With the go-x `keyring` module, adapt one purpose:

```go
type verifierSealer struct{ kr *keyring.Keyring }

func (s verifierSealer) Seal(aad, pt []byte) ([]byte, error) { return s.kr.Seal("oidc-verifier", aad, pt) }
func (s verifierSealer) Open(aad, ct []byte) ([]byte, error) { return s.kr.Open("oidc-verifier", aad, ct) }
```

Flows last at most ten minutes, so rotating the sealing key needs no
migration: keep the previous key readable for ten minutes.
