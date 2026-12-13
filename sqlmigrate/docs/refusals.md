---
title: Refusals, checksums and repairs
weight: 20
summary: Why Up refuses a database (too new, unknown, changed or out-of-order migrations), what each error means and how to get going again.
---

`Up` compares the migrations table with the migrations the program knows
before it applies anything. When they disagree in a way that forward
migration cannot fix, it refuses and changes nothing. `Status` gives the
same information as lists, and `Status.Err` returns the error `Up` would.

Branch on the sentinels with `errors.Is`:

```go
_, err := m.Up(ctx, db)
switch {
case errors.Is(err, sqlmigrate.ErrTooNew):
    return fmt.Errorf("this release is older than the database; upgrade or restore a backup: %w", err)
case err != nil:
    return err
}
```

## ErrTooNew: the database is ahead

The database has a version applied that is higher than every migration
this program knows: a newer release migrated it and an older one is now
starting (a rollback of the deploy, an old binary on a laptop). Running
would mean using a schema the program does not understand, so it is
refused.

Fix: run the newer release, or restore a backup taken before the upgrade
(the `WithBeforeApply` snapshot exists for this).

## ErrUnknown: an applied migration is gone

An applied version is lower than the latest known one but is not among the
known migrations: a migration file was deleted or renumbered after it ran.

Fix: put the migration back under its original version. Migrations that
have run anywhere are history; change the schema with a new migration
instead.

## ErrChecksum: an applied migration changed

For every applied SQL migration, the recorded checksum (SHA-256 of its text,
see `Checksum`) must match the text the program has now. A mismatch means
the file was edited after it ran, so databases migrated before and after
the edit can differ.

CRLF line endings count as LF, so a checkout that converts line endings is
not an edit; any other change is, including whitespace and comments.

Fix, in order of preference:

1. Revert the edit and put the change in a new migration.
2. If the edit is deliberate and harmless (a comment, a typo in a comment)
   and every database already has the effect, record the new checksum:

   ```go
   sum := sqlmigrate.Checksum(newText)
   _, err := db.ExecContext(ctx,
       "UPDATE schema_migrations SET checksum = ? WHERE version = ?", sum, version)
   ```

3. Turn the check off with `WithChecksums(false)`. Checksums are still
   recorded, so it can be turned back on later.

Rows with an empty checksum are never compared: Go migrations, and rows
written by another runner before you switched (see [adopting](adopting.md)).

## ErrOutOfOrder: a pending migration is below the current version

A known migration that never ran has a version lower than the newest
applied one. This happens when two branches each add a migration, the
higher number merges and is deployed first, then the lower one arrives.
Applying it now would run migrations in a different order on different
databases, and skipping it would leave the schema incomplete, so neither
happens.

Fix: renumber the new migration above the current version (it has not run
anywhere that matters yet), or, for a database that can be rebuilt, restore
it from a point below the missing version and migrate forward.

## MigrationError: a migration failed

Not a refusal: a migration started and failed. Its transaction was rolled
back and `Up` stopped; the migrations before it stay applied and are in
`Result.Applied`. `*MigrationError` carries the version and name, and wraps
the database error:

```go
res, err := m.Up(ctx, db)
if me, ok := errors.AsType[*sqlmigrate.MigrationError](err); ok {
    logger.Error("migration failed", "version", me.Version, "name", me.Name,
        "at", res.To, "err", me.Err)
}
```

Fix the migration (it never committed, so editing it is fine) and start
again. On MySQL, DDL commits on its own: check what the failed migration
already changed before running it again.
