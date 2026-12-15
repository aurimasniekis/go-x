# sqlkeystore

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/sqlkeystore.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/sqlkeystore)

SQLite KeyStore for keyring, plus a resumable column resealer that rewraps sealed columns after a key rotation and reports key versions in use.

`Store` keeps the wrapped data keys and the canary of a
[`keyring`](../keyring/README.md) in two SQLite tables, next to the data they
protect, so that backups hold both and restore together. After a rotation,
`ResealColumns` re-encrypts the old values in batches, safely next to
concurrent writers, and says which key versions are still in use, so you know
when an old key can be retired.

## Install

```sh
go get github.com/aurimasniekis/go-x/sqlkeystore@latest
```

The module uses [`sqlitedb`](../sqlitedb/README.md); import a SQLite driver
(`modernc.org/sqlite`) once in your program.

## Usage

```go
db, _ := sqlitedb.Open(ctx, "app.db")
_ = sqlkeystore.Install(ctx, db) // creates and verifies the STRICT tables; safe on every start

kr, err := keyring.Load(ctx, sqlkeystore.New(db), wrapper, []keyring.Purpose{"field"})

// After kr.Rotate(ctx, "field"), run from a background job until Done:
cols := []sqlkeystore.Column{{Table: "users", IDColumn: "id", BlobColumn: "totp", Purpose: "field"}}
rep, err := sqlkeystore.ResealColumns(ctx, db, kr, cols, 500)
if rep.Done {
    err = kr.Retire(ctx, "field", 1)
}
```

`Store` passes the `keyringtest.Run` conformance suite. Tests need no
network: use `sqlitetest.Open` for a throwaway database.

## Guides

- [Key store and schema](docs/store.md): the tables, table names, `Verify`, upgrading from v0.1, concurrency and testing.
- [Reseal after a rotation](docs/reseal.md): batches, resuming, conflicts and
  retiring old versions.
- [Coming from go-spaceman](docs/migration.md): why its key table cannot be
  read directly and how to move.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
