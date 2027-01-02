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
- `Handler` and `Client` distribute the active version over HTTP, with long
  polling. A client never takes an older version than it holds.
- Followers report what they serve. `Converged` says who applied a version,
  and `Done` whether every known one did.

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

## Other processes

```go
// In the process that has the database.
if err := revisions.InstallFollowers(ctx, db); err != nil {
    return err
}
mux.Handle("/revisions", revisions.Handler(store, authorize)) // authorize says who asks

// In a follower.
client, err := revisions.NewClient("https://config.example.com/revisions", httpClient)
// ...
load := client.Loader("rules")
r, head, err := load(ctx, revisions.Head{}) // later: load(ctx, head)
// ... apply r.Content, then say so
err = client.Report(ctx, revisions.Follower{
    Name: "rules", Sequence: head.Sequence, Digest: head.Digest, MaxAge: time.Minute,
})

// Back in the first process.
c, err := store.Converged(ctx, "rules", head.Sequence)
// c.Applied, c.Behind, c.Silent
if c.Done() && len(c.Missing("gateway-1", "gateway-2")) == 0 {
    // Every expected follower said that it applied it.
}
```

`Done` rests on what followers report, and `Expired` is a weaker statement
about the ones that went quiet. `Converged` knows only those that reported. Read
[distributing versions](docs/distribution.md) before you rely on it.

## Keep a document loaded

`Live` loads the active revision, compiles it, keeps it fresh with
`policy/live`, tells what acts on it, and then reports it:

```go
// source is the *Store in the process with the database, a *Client elsewhere.
doc, err := revisions.NewLive(source, "rules", compile, revisions.WithFollowerID("gateway-1"))
if err != nil {
    return err
}
go func() {
    _ = doc.Run(ctx, revisions.Target{
        Invalidate: gateway.Invalidate, // decide again what was decided before
        Pending:    gateway.Pending,    // what still runs under an older decision
    })
}()

snapshot, err := doc.Value().Get() // refuses what is too old
```

Leave `WithFollowerID` out with a `*Client`, whose server knows who it is. Use
`doc.Validate` as the validator of activations. Read
[following the active version](docs/following.md).

## Rules to know

- A validator is required for every activation, and sees one document. It
  checks nothing across names.
- A Tx method can run more than one statement. On any error, roll back. Give
  it a transaction: a `*sql.Conn` must be inside `BEGIN`.
- "Immutable" and "validated" hold for writes through this package. Anyone who
  can write the database can activate anything. The digest finds accidental
  damage to content, not changes to the head, author or note. Validate again
  when you load.
- `ExpectActive` does not see a change from 1 to 2 and back. Set
  `ExpectSequence` for an activation prepared ahead of time.
- With `sqlitedb`'s default `synchronous=NORMAL`, a power cut can undo an
  activation that returned success. Use `WithSynchronous(SynchronousFull)` if
  that matters.
- `ActivateTx` runs the validator inside your transaction, which blocks other
  writers for as long as it runs.
- Documents are at most 1 MiB unless `WithMaxContentSize` says otherwise.
- Nothing limits how many versions or names there are; run `Prune`.
- The content is stored as it is, not encrypted: do not put secrets in it.
- `Author` is what the caller says. The package does no authentication, no
  authorization and no audit.
- To restore a backup, first stop every process that has the database open; a
  replaced file is not noticed. Activate the right version before followers
  start. Read [restoring a backup](docs/versions.md).

## Guides

- [Versions and activation](docs/versions.md): conflicts, rollback, several
  names at once, pruning and restoring a backup.
- [Following the active version](docs/following.md): load it into a running
  program, with or without `policy/live`.
- [Distributing versions and convergence](docs/distribution.md): the HTTP
  handler and client, long polling, follower reports and `Converged`.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
