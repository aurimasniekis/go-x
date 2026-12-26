---
title: Secrets and key rotation
weight: 20
summary: "Where secrets are stored, what binds them to their row, and how to reseal them after a key rotation."
---

## Storage

Values are JSON in `settings_sections`, one row per section. Secrets are rows of
`settings_secrets`, apart from the values, with these columns:

- `id`: the section and the secret name joined by `/`, for example
  `smtp/password`;
- `section`, `name`;
- `sealed`: what the `Sealer` returned;
- `updated_at`: Unix milliseconds.

The additional data of a sealed value is `keyring.AAD("settings", id)`, so a
value copied to another row does not open (`ErrSecretUnreadable`). It does not
depend on the table name, so see the next section.

## One purpose per table set

Use one keyring purpose per table set (the pair of tables of one
`settings.WithTables`, or the default pair):

- every section stored in the same tables gets a sealer of the **same** purpose;
- every other table set gets a **different** purpose.

Resealing reads a whole table under one purpose: with two purposes in one table,
`ResealColumns` stops at the first row of the other one, every time, and the
rotation cannot finish. The separate purpose also stops a sealed value moved
between table sets (between two tenants, say) from opening, which the additional
data alone does not.

## Undeclared and renamed secrets

A secret that the section no longer declares stays in the table: the API cannot
clear it (`ErrUnknownSecret`), and declaring the name again brings the old value
back. Delete it with:

```sql
DELETE FROM settings_secrets WHERE section = 'smtp' AND name = 'password';
```

The ID is part of the additional data, so renaming a section or a secret (or
editing its row) makes the value unreadable. To rename, open it with the old
declaration and save it with the new one in one transaction:

```go
err := db.Tx(ctx, "smtp.rename-secret", func(tx *sqlitedb.Tx) error {
    set, err := oldSection.SecretsSet(ctx, tx)
    if err != nil || !set["pass"] {
        return err
    }
    old, err := oldSection.Secret(ctx, tx, "pass")
    if err != nil {
        return err
    }
    values, version, err := newSection.Get(ctx, tx)
    if err != nil {
        return err
    }
    if _, err := newSection.Put(ctx, tx, values,
        map[string]settings.SecretChange{"password": settings.Replace(old.Reveal())}, version); err != nil {
        return err
    }
    _, err = tx.ExecContext(ctx, "DELETE FROM settings_secrets WHERE id = ?", "smtp/pass")
    return err
})
```

A renamed section starts at version 0 with the defaults, so read the values
from the old section, and delete its row in `settings_sections` too.

## Turn a plain field into a secret

Moving a field from `T` to `Secrets` does not move the stored value: `Get` no
longer shows it, but it stays in `settings_sections.value` until the next `Put`,
and `SecretsSet` says false. Migrate once, in one transaction, reading with the
old type and writing with the new one:

```go
// oldSection: the same name and tables, with Password still a field of T.
err := db.Tx(ctx, "smtp.secret-migration", func(tx *sqlitedb.Tx) error {
    old, version, err := oldSection.Get(ctx, tx)
    if err != nil || version == 0 {
        return err
    }
    set, err := newSection.SecretsSet(ctx, tx)
    if err != nil || set["password"] {
        return err
    }
    _, err = newSection.Put(ctx, tx, NewSMTP{Host: old.Host, Port: old.Port},
        map[string]settings.SecretChange{"password": settings.Replace(old.Password)}, version)
    return err
})
```

The plaintext may still be in backups, in the write-ahead log and in free pages
of the database file.

## Rotate keys

`settings` does not import
[sqlkeystore](../../sqlkeystore), but its secrets table is one ID column and one
sealed column, which is what `sqlkeystore.ResealColumns` works on. Describe the
column like this, with the purpose of the keyring sealer you pass to
`settings.Secrets`:

```go
var settingsColumn = sqlkeystore.Column{
    Table:      settings.DefaultSecretsTable,
    IDColumn:   "id",
    BlobColumn: "sealed",
    Purpose:    "settings",
    AAD:        func(id string) []byte { return keyring.AAD("settings", id) },
}
```

The `AAD` function is required: the default of `ResealColumns` differs, and no
value would open. Rotate in this order (see also keyring's
[rotation guide](../../keyring/docs/rotation.md)):

1. Rotate the purpose.
2. Call `Reload` on the keyring of **every** process that uses the database.
   Until then a process keeps sealing with the old version.
3. Let the writes that started before the reload finish: one may have sealed
   with the old version and not committed yet.
4. Reseal until done.
5. Check with `VersionsInUse` that nothing uses the old version.
6. Only then retire it.

Retiring earlier can lose a secret for good: a value sealed with a retired
version can never be opened again.

```go
version, err := kr.Rotate(ctx, "settings")
if err != nil {
    return err
}
// Steps 2 and 3: have every process call kr.Reload(ctx), and wait for the
// writes in flight. How is up to the application.
cols := []sqlkeystore.Column{settingsColumn}
for {
    rep, err := sqlkeystore.ResealColumns(ctx, db, kr, cols, 100)
    if err != nil {
        return err
    }
    if rep.Done {
        break
    }
}
usage, err := sqlkeystore.VersionsInUse(ctx, db, cols)
if err != nil {
    return err
}
for _, u := range usage {
    if u.Version < version {
        return fmt.Errorf("version %d still seals %d values", u.Version, u.Count)
    }
}
for _, old := range oldVersions { // the versions below version
    if err := kr.Retire(ctx, "settings", old); err != nil {
        return err
    }
}
```

List every column sealed with a purpose in the same calls before you retire a
version of it. Resealing does not change a section's version.

## Another sealer

`Sealer` has two methods, so anything that authenticates the additional data
works. Its errors must not contain the plaintext.
