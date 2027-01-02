---
title: Tamper evidence
weight: 30
summary: "The hash chain over audit events lives in the auditchain module: what it gives, what it does not, and what to do to keep events intact."
---

The hash chain is not part of this module. The
[auditchain](https://pkg.go.dev/github.com/aurimasniekis/go-x/auditchain)
module, released separately, stores audit events in SQLite as a SHA-256 hash
chain: each row carries the hash of the row before it, so editing, deleting or
reordering stored events is found by `Store.Verify`.

## What the chain does not cover

The hash is unkeyed, so anyone who can write the whole database can recompute
every hash of a rewritten chain, and deleting the newest events leaves a shorter,
valid chain. Keep the head (`Result.HeadSeq` and `Result.HeadHash`) exported
regularly to somewhere that party cannot write, such as a log pipeline or a
signed note. See the
[verify and prune guide](https://pkg.go.dev/github.com/aurimasniekis/go-x/auditchain)
for how to compare a saved head later.

## How events fit

Events are stored as the [`Event`](../event.go) type defined here, unchanged:
`Store.Append` and `Store.Write` take an `audit.Event`, and
`Store.WriteTx` writes it in the caller's transaction, so the chain needs no
change to code that records events.

## What to do

- Keep the fields of each event intact (the conformance suite in `audittest`
  checks this), and give each event its ID from the recorder. The ID lets a
  stored event be found by ID, and a repeated delivery be recognised: a write
  of the same event again returns `auditchain.ErrDuplicate`, and a different
  event under that ID returns `auditchain.ErrIDReused` (see the
  [recording guide](https://pkg.go.dev/github.com/aurimasniekis/go-x/auditchain)).
- Keep details JSON-encodable; the recorder already refuses anything else,
  so every stored event can be hashed.
- Store events append-only: no updates, deletes only by a retention job
  that records its own `audit.purge` style event, or by `Store.Prune`,
  which keeps an anchor so the rest still verifies.
- Ship events off the machine (for example through the slog sink to a log
  pipeline) when you need evidence that survives a compromised host.
