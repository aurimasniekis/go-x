---
title: Format and sealing
weight: 30
summary: "The tables, the hashed fields, sealed details and why the chain is not go-spaceman's format."
---

## Tables

`New` installs them (see `auditchain.Install`): it creates what is missing and
fails with `ErrSchemaMismatch` when a table of that name exists with other
columns or without STRICT. Both are STRICT. The names are `WithEventsTable` and
`WithPruneTable`; the SQL is `auditchain.Schema` (`SchemaFor` for other names)
and `auditchain.Verify` checks a database whose schema an app manages itself.
They are part of the module's contract; do not change rows by hand.

- `audit_events`: `seq` (primary key, from 1), `id` (`evt_` and a lowercase ULID unless the caller or `WithIDFunc` supplies one), `at` (Unix
  milliseconds), `action`, `outcome`, `reason`, the actor, target and request
  fields, `details` (JSON text), `sealed` (blob), `prev_hash` and `hash`.
  Optional strings are stored empty, never NULL.
- `audit_prune`: one row with `through_seq`, `through_hash`, `through_at` and
  `pruned`, the anchor left by `Prune`.

## The hash

`hash = SHA-256(prev_hash || field(label) || field(seq) || field(at) || field(id) || ... || field(sealed))`

where `field(x)` is an 8-byte big-endian length followed by the bytes, `seq` and
`at` (Unix milliseconds) are 8-byte big-endian integers, the label is `go-x/auditchain/v2`, and the
first event's `prev_hash` is 32 zero bytes. The strings are, in order: ID,
action, outcome, reason, actor kind, ID, name, via, run and channel, target kind,
ID and name, request ID, correlation ID, IP address, user agent, via, and the
plain details JSON. Length prefixes mean that no two different rows hash the same
input.

## Threat model

The hash is unkeyed SHA-256, so the chain is tamper-evident, not tamper-proof:
someone with full write access to the database can rewrite every row and
recompute every hash, and Verify will accept the result. Tamper evidence against
them needs the head (`HeadSeq`, `HeadHash` from Verify) exported regularly to
somewhere they cannot write. The chain does catch edits, deleted or reordered
events and forged prune anchors by anyone who cannot do that rewrite.

## Sealed details

With `WithSealer(kr.Sealer("audit"))` the Details of an event are encoded as JSON
and sealed with AES-256-GCM through keyring, with additional data bound to the
event's ID and sequence number (`keyring.AAD("auditchain", "details", id, seq)`).
The plain `details` column then holds `{}` and the ciphertext goes in `sealed`.

- The chain hashes the ciphertext: Verify works without the key.
- A Store without the sealer lists sealed events (`Record.Sealed`) with nil
  details; a Store with another key fails with a keyring error.
- Copying a sealed value to another event breaks the hash and fails to open.
- Rotating the keyring does not touch old events: `Open` finds the version that
  sealed each one. Re-sealing would change the ciphertext and so the chain, which
  is why this module does not do it.

Only Details are sealed; action, actor, target, reason and request fields stay in
plain columns so they can be queried. Put anything confidential in Details.

## Not go-spaceman's format

go-spaceman's `audit_events` chain uses a smaller field set (actor type and ID,
target type and ID, source IP, correlation ID) and the label
`spaceman/audit/v1`, and its own time unit. go-x events have
more fields, and a chain is only verifiable over the exact fields it hashed, so
the two cannot verify each other's rows. To move a log, read the old events and
append them here with their original times; the new chain starts fresh.
