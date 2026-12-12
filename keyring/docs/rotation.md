---
title: Rotate keys
weight: 20
summary: "Rotate a purpose's key, reseal stored values in the background, retire old versions safely across several processes, and replace the key-encryption key."
---

There are two kinds of rotation:

- **Data key rotation** (`Keyring.Rotate`) adds a new version of one
  purpose. New values use it; old values still open until they are
  resealed and the old version is retired. Do it on a schedule, or after a
  suspected leak of the database and the KEK together.
- **KEK rotation** (`RotateWrapper`) rewraps every data key under a new
  key-encryption key. Sealed values do not change. Do it when the KEK may
  have leaked, or when moving it to a KMS.

## Rotate a purpose

```go
version, err := kr.Rotate(ctx, "field")
if errors.Is(err, keyring.ErrConflict) {
    // Another process created this version first: reload and retry.
}
```

`Rotate` stores the new version and makes it active in this keyring.
Other processes keep sealing with the old version until they call
`Reload`. Values sealed with the new version fail to open there with
`ErrUnknownVersion` until then, so reload every process soon after a
rotation: on a signal, from a notification, or on a timer. Reloading on
`ErrUnknownVersion` is also fine.

## Reseal stored values

A background job finds values sealed with an old version and reseals
them. Read each row, reseal outside any transaction, and write it back
only if it still holds the value you read (compare-and-swap), so that a
concurrent update is never overwritten:

```go
for _, row := range rows { // SELECT id, totp_secret FROM users WHERE totp_secret IS NOT NULL
    if !kr.NeedsReseal("totp", row.Secret) {
        continue
    }
    aad := keyring.AAD("users", "totp_secret", row.ID)
    fresh, err := kr.Reseal("totp", aad, row.Secret)
    if err != nil {
        return err
    }
    // UPDATE users SET totp_secret = $1 WHERE id = $2 AND totp_secret = $3
    _, err = db.ExecContext(ctx, update, fresh, row.ID, row.Secret)
}
```

Run it in batches until no row needs resealing. `SealedVersion` reads the
version of a stored value without keys, for counting what is left.

MAC tags cannot be recomputed without the original secret. For a MAC
purpose, keep the old version until every digest made with it has expired
or been replaced (count them with `TagVersion`), or accept that the old
tokens stop working.

## Retire an old version

```go
err := kr.Retire(ctx, "field", 1)
```

Retiring deletes the wrapped key from the store (`KeyStore.RetireKey`
must erase it) and from this keyring. Values sealed with it can never be
opened again. Other processes keep the key in memory, and keep opening
values with it, until they `Reload`. Retire only when:

1. every process has reloaded since the rotation (otherwise one may still
   seal new values with the old version), and
2. no stored value or digest needs it: the reseal job finds nothing.

`Retire` refuses the active version (`ErrActiveKey`). Version numbers
are never reused: the next rotation after a retirement still counts up.

## Replace the key-encryption key

```go
newKEK, err := keyring.NewLocalWrapper(keyring.GenerateKEK())
n, err := keyring.RotateWrapper(ctx, store, oldKEK, newKEK)
```

`RotateWrapper` checks the canary with the old KEK, rewraps each key that
is not retired with a compare-and-swap on its wrapper ID, and rewraps the
canary last. Running keyrings are unaffected (they hold unwrapped keys);
restart them with the new KEK afterwards, and restart any process still
running with the old KEK: its next `Load` or `Reload` fails with
`ErrWrongWrapper`. Avoid rotating data
keys while it runs.

If it stops halfway (a crash, a store error), `Load` fails with both KEKs
(`ErrWrongWrapper`). Run `RotateWrapper` again with the same arguments:
keys already under the new KEK are checked and skipped. Keep the old KEK
until it has finished.

## Audit

`WithAudit` records every change to the stored keys:

```go
kr, err := keyring.Load(ctx, store, kek, purposes,
    keyring.WithAudit(func(ctx context.Context, e keyring.Event) {
        auditLog.Record(ctx, e.Action, "purpose", e.Purpose, "version", e.Version)
    }))
```

The actions are `keyring.key.create`, `keyring.key.rotate`,
`keyring.key.retire`, `keyring.key.rewrap`, `keyring.canary.create` and
`keyring.canary.rewrap`. Events carry no key material.
