---
title: Tamper evidence
weight: 30
summary: "Hash-chained audit logs are not in this release: what is planned, why Event will not change, and what to do until then."
---

This release has no hash chain. An audit log written through this module
is as trustworthy as the storage it lands in: anyone who can write to that
storage can change or delete events without a trace.

## What is planned

A later release is planned to add a tamper-evident chain over stored
events:

- each stored record carries a sequence number, the hash of the previous
  record and its own hash;
- the hash is SHA-256 over the previous hash and a canonical JSON encoding
  of the event (sorted keys, no insignificant whitespace, UTC times);
- a verifier walks the records in order and reports the first one whose
  hash or link does not match.

The chain fields will live on a record type that wraps an
[`Event`](../event.go), not on the event itself, so code that records
events and sinks that store them will keep working unchanged.

## What to do until then

- Keep the fields of each event intact (the conformance suite in
  `audittest` checks this), and give each event its ID from the recorder:
  ULIDs sort by time, which a chain needs.
- Keep details JSON-encodable; the recorder already refuses anything else,
  so every stored event can be hashed later.
- Store events append-only: no updates, deletes only by a retention job
  that records its own `audit.purge` style event.
- Ship events off the machine (for example through the slog sink to a log
  pipeline) when you need evidence that survives a compromised host.
