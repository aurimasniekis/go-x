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
depend on the table name. A secret that the section no longer declares stays in
the table until you delete it.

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
value would open. After rotating, reseal until done, then retire the old
versions:

```go
if _, err := kr.Rotate(ctx, "settings"); err != nil {
    return err
}
for {
    rep, err := sqlkeystore.ResealColumns(ctx, db, kr, []sqlkeystore.Column{settingsColumn}, 100)
    if err != nil {
        return err
    }
    if rep.Done {
        break
    }
}
```

List every column sealed with a purpose in the same call before you retire a
version of it. Resealing does not change a section's version.

## Another sealer

`Sealer` has two methods, so anything that authenticates the additional data
works. Its errors must not contain the plaintext.
