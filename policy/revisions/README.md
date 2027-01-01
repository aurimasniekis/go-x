# policy/revisions

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/policy/revisions.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/policy/revisions)

Immutable numbered versions of named documents in SQLite, with validated activation, rollback and pruning.

A document is any bytes under a name: a rules file, a routing table, a prompt
or e-mail template. The package does not parse it.

- `Append` adds the next version of a name. It is not active yet.
- `Activate` runs your validator and only then makes the version active.
  Activating an older version is a rollback.
- Both name what they expect to be there, so no writer overwrites another.
- Every activation raises a per-name sequence, so followers can order what
  they see.
- `Prune` deletes old versions, never the active one.

## Install

```sh
go get github.com/aurimasniekis/go-x/policy/revisions@latest
```

## Usage

```go
db, err := sqlitedb.Open(ctx, path) // import _ "modernc.org/sqlite"
// ...
if err := revisions.Install(ctx, db); err != nil {
    return err
}
store, err := revisions.New(db)
// ...

latest, err := store.Latest(ctx, "rules")
// ...
r, err := store.Append(ctx, revisions.Draft{Name: "rules", Content: body, Author: user}, latest)
// ...

var active int64 // 0: nothing is active yet
_, head, err := store.Active(ctx, "rules")
switch {
case err == nil:
    active = head.Number
case !errors.Is(err, revisions.ErrNotActive):
    return err
}
head, err = store.Activate(ctx, revisions.Activation{Name: "rules", Number: r.Number, ExpectActive: active},
    func(ctx context.Context, name string, content []byte) error {
        return check(content) // any error: not activated
    })
```

A real editor sends the numbers it showed to its user instead of reading them
just before writing: that is what catches an edit made in between.

## Rules to know

- A validator is required for every activation, and sees one document. It
  checks nothing across names.
- A Tx method can run more than one statement. On any error, roll back.
- `ActivateTx` runs the validator inside your transaction, which blocks other
  writers for as long as it runs.
- Documents are at most 1 MiB unless `WithMaxContentSize` says otherwise.
- Nothing limits how many versions or names there are; run `Prune`.
- The content is stored as it is, not encrypted: do not put secrets in it.
- `Author` is what the caller says. The package does no authentication, no
  authorization and no audit.
- A restored backup can repeat sequences that followers have seen. Read
  [restoring a backup](docs/versions.md) before you rely on them.

## Guides

- [Versions and activation](docs/versions.md): conflicts, rollback, several
  names at once, pruning and restoring a backup.
- [Following the active version](docs/following.md): load it into a running
  program, with or without `policy/live`.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
