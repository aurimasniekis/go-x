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
n, size, err := store.PrunePreview(ctx, cutoff) // what Prune would delete; size is an estimate
total, totalSize, err := store.Size(ctx)  // the whole log, measured the same way
deleted, err := store.Prune(ctx, cutoff)  // keeps an anchor; chain still verifies
deleted, err = store.PruneChecked(ctx, cutoff, check) // check runs first in each batch and can stop it
removed, err := store.PruneMeasured(ctx, cutoff, nil) // removed.Events, removed.Bytes
recs, err := store.Query(ctx, auditchain.Filter{Action: "project.rename"})
page, err := store.List(ctx, auditchain.ListOptions{ActorID: "u1", Limit: 50}) // page.NextCursor for the next page
```

`audit.Recorder` fills the ID, time, outcome, actor and request metadata
before the Store sees the event; `Store.Append` stores what it is given
(an empty ID becomes `evt_` and a lowercase ULID, see `WithIDFunc`).

An event whose ID is already stored is refused: with an error wrapping
`auditchain.ErrDuplicate` when it is the same event, and
`auditchain.ErrIDReused` when another event has that ID, which is not recorded.
A sender that may deliver twice drops the first and keeps the second. See
[Recording events](docs/recording.md),
"A writer that buffers".

## Listing in pages

`Store.List` is for screens such as an audit page. It returns a `Page` with up
to `Limit` records (default `DefaultListLimit`, at most `MaxListLimit`),
newest first (`Oldest: true` reverses), ordered by time and then sequence
number, and a `NextCursor` that is empty on the last page. Filters: `Since`
(inclusive) and `Until` (exclusive), `Action`, `ActionPrefix`, `Via`,
`Outcome`, `ActorID`, `TargetKind` and `TargetID` (`Filter`, for `Query`, has
the same ones). Pass the cursor back with the same filters and
ordering; a cursor that is garbled or from the other ordering returns an error
wrapping `auditchain.ErrInvalidCursor`. It needs no schema change: the
ordering uses the existing `at` index. `Query` stays for walking the chain by
sequence number. See [Listing and filtering](docs/listing.md) for the action
prefix, the channel and indexes.

## Exact numbers in Details

`Details` is a `map[string]any`, and by default its numbers come back as
`float64`, which rounds integers above 2^53. Create the Store with
`auditchain.WithUseNumber()` to get every number as a `json.Number` with
its exact stored text:

```go
store, err := auditchain.New(ctx, db, auditchain.WithUseNumber())
// ...
recs, err := store.Query(ctx, auditchain.Filter{})
id, err := recs[0].Event.Details["id"].(json.Number).Int64() // checked in real code
```

It changes only how `Query` and `List` decode: nothing stored or hashed is
different, so it works on existing chains.

## Tables, time and verification

`New` installs two STRICT tables, `audit_events` and `audit_prune`, and
fails with an error wrapping `auditchain.ErrSchemaMismatch` when a table of
that name already exists with other columns or without STRICT. Times (`at`,
`through_at`) are INTEGER Unix milliseconds. Apps that keep their schema in
their own migrations copy `auditchain.Schema` into one and call
`auditchain.Verify(ctx, db.Read())` afterwards (`Store.Verify` checks the hash
chain, not the schema). `auditchain.Install` does the install alone.

For other names use `WithEventsTable("app_audit")` and
`WithPruneTable("app_audit_prune")`, and `auditchain.Tables` with
`SchemaFor`, `Install` and `Verify` outside a Store.

## Upgrading from before milliseconds (v0.1)

The hash covers the time, so the conversion from microseconds to
milliseconds changes the hash of every event and **an existing chain cannot
be converted in place**: its stored hashes would no longer verify (the hash
label is now `go-x/auditchain/v2`). The tables are also renamed and STRICT.
Verify the old chain with the old version first, then keep it as an archive
and let the new version start a new chain:

```sql
ALTER TABLE auditchain_events RENAME TO auditchain_events_v0;
ALTER TABLE auditchain_prune RENAME TO auditchain_prune_v0;
```

To carry the events over, read the archived rows (with the old version, for
sealed details) and `Append` them to the new Store with their original IDs
and times; the new chain starts fresh, as when moving from another format.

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

The chain format is **not** compatible with the table of the same name,
`audit_events`, in go-spaceman. go-x events carry more fields (actor name, run and channel,
target name, reason, request metadata and the user agent), the hashed bytes start with the label `go-x/auditchain/v2`
where go-spaceman's start with `spaceman/audit/v1`. The idea is the same
(length-prefixed fields, `hash = SHA-256(prev_hash || row)`, a pruned prefix
with an anchor), but a chain cannot be verified across the two. Migrating
means re-appending the events.

## Guides

- [Recording events](docs/recording.md): transactions, the Recorder, atomicity and concurrency.
- [Listing and filtering](docs/listing.md): pages, the action prefix, the channel and indexes.
- [Verifying and pruning](docs/verify-and-prune.md): what Verify proves, anchoring the head, retention.
- [Format and sealing](docs/format.md): the tables, the hashed fields, sealed details and the go-spaceman difference.
- [Testing](docs/testing.md): conformance, tamper tests and offline databases.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
