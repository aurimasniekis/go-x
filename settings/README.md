# settings

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/settings.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/settings)

Typed settings sections in SQLite: validated values with versions for optimistic
concurrency and sealed, write-only secrets.

- A section is a struct with defaults and a validator, declared once.
- A new field gets its default; a removed map entry stays removed.
- Every write names the version it is based on, so no update is lost.
- Secrets are sealed in their own table. An empty value keeps one, only an
  explicit clear removes it, and they never appear in values, errors or the
  result of a write.

## Install

```sh
go get github.com/aurimasniekis/go-x/settings@latest
```

## Usage

```go
type SMTP struct {
    Host string `json:"host"`
    Port int    `json:"port"`
}

// kr is a loaded *keyring.Keyring with a "settings" purpose.
section := settings.MustDefine("smtp", SMTP{Host: "localhost", Port: 25},
    func(v SMTP) error {
        if v.Port < 1 || v.Port > 65535 {
            return errors.New("port must be between 1 and 65535")
        }
        return nil
    },
    settings.Secrets(kr.Sealer("settings"), "password"))

db, err := sqlitedb.Open(ctx, path) // import _ "modernc.org/sqlite"
// ...
if err := settings.Install(ctx, db); err != nil {
    return err
}

values, version, err := section.Get(ctx, db.Read())
// ... change values ...
err = db.Tx(ctx, "smtp.save", func(tx *sqlitedb.Tx) error {
    _, err := section.Put(ctx, tx, values,
        map[string]settings.SecretChange{"password": settings.Replace(input)}, version)
    return err
})
password, err := section.Secret(ctx, db.Read(), "password") // redact.Secret[string]
```

Any [`Sealer`](options.go) works in place of the keyring one.

## Rules to know

- `T` must be a struct that encodes field by field, and every value in it must
  survive `encoding/json`. `redact` types and `SecretChange` are refused at any
  depth (declare a secret with `Secrets`); other types with a lossy encoding
  are not supported and not detected. No JSON field, at any depth, may have the
  name of a secret.
- Defaults apply per top-level field. A stored nested struct or map replaces its
  default as a whole, so a field added inside a nested struct reads as zero.
- Renaming a JSON field loses its stored value. Renaming a section or secret
  needs its secrets sealed again.
- `Put` drops stored fields that `T` does not have, so an older version of an
  application (a rollback, a rolling deploy) erases newer ones. Top-level ones
  are listed in `Result.Changed`; fields inside nested structs are lost without
  a trace.
- Turning a plain field into a secret leaves the plaintext stored until you
  [migrate it](docs/secrets.md).
- Use one keyring purpose per table set, and a different one for every other
  table set.
- A stored value that is not a JSON object is an error (`ErrInvalid`), never the
  defaults; `Put` repairs it.
- `Put` needs a transaction and refuses a `*sql.DB`.
- The validator runs on writes only. To require a secret, check `SecretsSet`.

## Guides

- [Serve settings over HTTP](docs/http.md): versions as ETags, secret changes in
  request bodies, errors and audit events.
- [Secrets and key rotation](docs/secrets.md): the tables, sealing and resealing
  with sqlkeystore.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
