# sqlidempotency

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/sqlidempotency.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/sqlidempotency)

SQLite store for humakit's Idempotency-Key replay: records survive restarts, with expiry and purge, through sqlitedb.

[humakit](../humakit)'s `MemoryIdempotencyStore` loses its records when the
process restarts. `sqlidempotency.Store` implements the same
`humakit.IdempotencyStore` interface over [sqlitedb](../sqlitedb), so a client
that retries after a restart still gets the original result. It is a separate
module so that humakit stays free of a database dependency.

## Install

```sh
go get github.com/aurimasniekis/go-x/sqlidempotency@latest
```

## Usage

```go
db, _ := sqlitedb.Open(ctx, path)
_ = sqlidempotency.Install(ctx, db) // table http_idempotency; WithTable renames it
store, _ := sqlidempotency.New(db, sqlidempotency.WithTTL(48*time.Hour))

ix := &humakit.Idempotency{Store: store}
out, replayed, err := humakit.Idempotent(ctx, ix, principalID+":create-order", in.Key, in.Body,
    func() (Order, error) { return createOrder(ctx, in.Body) })
```

Records expire after the TTL (24 hours by default) and are deleted by
`store.Purge(ctx)`, which you run from a periodic job.

## Guides

- [Idempotency in SQLite](docs/sqlite-idempotency.md): schema, custom table
  names, migrations, expiry and purging, and running several processes.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
