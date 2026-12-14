---
title: Reseal after a rotation
weight: 20
summary: "Re-encrypt sealed columns in batches after keyring.Rotate, resume safely, and retire old key versions once nothing uses them."
---

`keyring.Rotate` creates a new active version but leaves existing values
sealed under the old one. Old versions cannot be retired until every value
that names them has been resealed. `ResealColumns` does that work in
batches, and `VersionsInUse` tells you what is left.

## Describe the columns

A `Column` names a table, an ID column (unique; TEXT or INTEGER), the column
holding the sealed values and the keyring purpose. The associated data a row
was sealed with must be reproducible from its ID: by default it is
`keyring.AAD(table, blobColumn, id)`; set `AAD` if your code sealed values
with another binding. NULL and empty values are skipped.

Identifiers are validated (`[A-Za-z_][A-Za-z0-9_]*`, at most 64 bytes) and
quoted; anything else returns `ErrInvalidColumn` before any query runs. Values
only travel as SQL parameters. Never build a `Column` from untrusted input
anyway: the check protects the SQL, not your schema.

## Run it until done

```go
for {
    rep, err := sqlkeystore.ResealColumns(ctx, db, kr, cols, 500)
    if err != nil {
        return err
    }
    if rep.Done {
        break
    }
}
```

- Each call reseals up to `batch` values **per column** and commits each
  column's batch in one transaction. Keep batches small enough that the
  writer is not held long (a few hundred rows).
- It is resumable: a call that fails or is canceled keeps what it committed,
  and the next call selects only values still older than the active version.
  Run it from a background job, a timer or after each deploy.
- `Report.Resealed` and `Report.Conflicts` count this call; `Report.InUse`
  lists the versions still in use over all columns, and `Report.Done` is true
  when none is older than the active version.
- Reload the keyring (`kr.Reload`) after another process rotated, so that
  `ActiveVersion` is current; a keyring never reseals to a version it has
  not loaded.

## Concurrent writers

A value is read, resealed in memory and written back with
`UPDATE ... WHERE id = ? AND blob = <old value>`. If the application
changed the row meanwhile, the update matches nothing, the newer value is
kept and the row counts in `Report.Conflicts`; the next call picks it up if
it still needs resealing.

## Errors

A value that cannot be opened (wrong AAD, malformed, a version the keyring has
not loaded) stops the call with the keyring's error (`keyring.ErrDecrypt`,
`ErrMalformed`, `ErrUnknownVersion`) naming the column and row. Fix or remove
that row; resealing never skips it silently. `VersionsInUse` returns
`keyring.ErrMalformed` for the same reason: a value that is not a sealed
value cannot be proven unused.

## Retire old versions

```go
usage, err := sqlkeystore.VersionsInUse(ctx, db, cols)
// {field 1 0} is absent: nothing uses version 1.
err = kr.Retire(ctx, "field", 1)
```

Include **every** column sealed with the purpose, in every table: a column
you forget is not counted. Retiring erases the wrapped key, so a value left
behind can never be opened again.
