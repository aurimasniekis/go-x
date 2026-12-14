---
title: Coming from go-spaceman
weight: 30
summary: "Why go-spaceman's key table cannot be read directly, and the steps to move its keys and sealed columns."
---

go-spaceman's `internal/keyring` is not byte-compatible with the
[`keyring`](../../keyring/README.md) module (different key derivation,
associated data and wrapped-key format; see its KEK guide). Its key table
therefore has no one-step mapping onto `keyring_keys`, and this module does
not read it. Moving takes a one-time migration:

1. Install the schema (`sqlkeystore.Install`) and load a `keyring.Keyring`
   over `sqlkeystore.New(db)` with the same purposes, with a KEK of your
   choice.
2. With the old code, open every sealed column.
3. Seal each plaintext again with `Keyring.Seal`, using the AAD of the
   column (`keyring.AAD(table, column, id)`), and write it back. Do it in
   batches and in a transaction per batch.
4. MACs and token digests cannot be converted; keep a verification window
   that accepts both, or ask users to re-authenticate.
5. Drop the old key table once nothing reads it.

From then on, rotate with `Keyring.Rotate` and use `ResealColumns` to
re-encrypt in the background.
