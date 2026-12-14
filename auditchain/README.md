# auditchain

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auditchain.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auditchain)

Tamper-evident audit log store on SQLite: audit events appended in the caller's transaction to a SHA-256 hash chain, details sealed by keyring, Verify and pruning with an anchor.

Each event is a row with the hash of the row before it. Editing, deleting or
reordering stored events makes [`Store.Verify`](https://pkg.go.dev/github.com/aurimasniekis/go-x/auditchain#Store.Verify)
report the first broken sequence number. Event details can be sealed with a
[keyring](../keyring) purpose, and old events can be pruned while the rest of
the chain still verifies.

## Install

```sh
go get github.com/aurimasniekis/go-x/auditchain@latest
```

## Usage

```go
store, err := auditchain.New(ctx, db, auditchain.WithSealer(kr.Sealer("audit")))
if err != nil {
    return err
}
rec := audit.New(store) // the Store is an audit.TxSink

err = db.Tx(ctx, "project.rename", func(tx *sqlitedb.Tx) error {
    // ... change the project with tx ...
    return rec.RecordTx(ctx, tx, audit.Event{Action: "project.rename"}) // same transaction
})

res, err := store.Verify(ctx)             // res.OK, res.BrokenAt, res.HeadHash
deleted, err := store.Prune(ctx, cutoff)  // keeps an anchor; chain still verifies
recs, err := store.Query(ctx, auditchain.Filter{Action: "project.rename"})
```

`audit.Recorder` fills the ID, time, outcome, actor and request metadata
before the Store sees the event; `Store.Append` stores what it is given.

## What it protects against

- **Detects** edits, deletions and reordering of stored events, and a prune
  anchor that no retained `audit.pruned` event backs (so deleting a prefix of
  history and forging an anchor is caught), by anyone who cannot also
  recompute the whole chain. The `audit.pruned` action is reserved:
  `Append`, `Write` and `WriteTx` refuse it (`ErrReservedAction`) so that
  only `Prune` can record one.
- **Does not detect** an attacker with full write access who rewrites the whole
  chain (the hash is unkeyed), or who removes the newest events. Tamper evidence
  against such an attacker needs the head exported regularly to somewhere they
  cannot write: keep `Result.HeadSeq` and `Result.HeadHash` somewhere the
  database's writers cannot reach (a log pipeline, a signed note) and compare.
- Sealed details stay confidential without the key; the chain covers the
  ciphertext, so verifying needs no key.

## Compatibility with go-spaceman

The chain format is **not** compatible with the `audit_events` table of
go-spaceman. go-x events carry more fields (actor name, run and channel,
target name, reason, request metadata and the user agent), the hashed bytes start with the label `go-x/auditchain/v1`
where go-spaceman's start with `spaceman/audit/v1`. The idea is the same
(length-prefixed fields, `hash = SHA-256(prev_hash || row)`, a pruned prefix
with an anchor), but a chain cannot be verified across the two. Migrating
means re-appending the events.

## Guides

- [Recording events](docs/recording.md): transactions, the Recorder, atomicity and concurrency.
- [Verifying and pruning](docs/verify-and-prune.md): what Verify proves, anchoring the head, retention.
- [Format and sealing](docs/format.md): the tables, the hashed fields, sealed details and the go-spaceman difference.
- [Testing](docs/testing.md): conformance, tamper tests and offline databases.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
