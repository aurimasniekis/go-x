# llm/memory

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/llm/memory.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/llm/memory)

Concurrency-safe memory for agents. Notes are plain Markdown files with
frontmatter. Each memory collection keeps one linear history of
content-addressed snapshots, like git without branches or a git binary. Many
agents can work at once: each gets a session, a copy of the notes in a folder
or in memory. A commit merges its changes onto whatever the collection
became in the meantime, file by file, and never fails because of a conflict.
Overlapping edits keep both versions. Opt in to strict mode
(`WithRejectStale`) and a write works like `git push` instead: a note that
changed since you read it is rejected with `ErrConflict` and its current
version, never merged or duplicated, so you re-read, redo the change and
retry. Merging is deprecated and will go away in favour of strict mode.
Storage is pluggable: memory, a local
directory, an object store (local disk or S3), or any `database/sql`
database.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/memory@latest
```

## Usage

```go
d, err := memory.NewDir(filepath.Join(dataDir, "memory")) // private, local directory
if err != nil {
    return err
}
store, err := memory.New(d, d)
if err != nil {
    return err
}
scope := memory.MustParseScope("project/demo/role/planner")

// One session per agent run: the agent edits plain files in Dir/<mount>/.
s, err := store.OpenSession(ctx, memory.SessionSpec{
    ID:       runID,
    Dir:      filepath.Join(dataDir, "runs", runID, "memory"),
    StateDir: filepath.Join(dataDir, "runs", runID, "state"),
    Mounts:   []memory.Mount{{Scope: scope, Write: true, Name: "role"}},
})
if err != nil {
    return err
}
// ... the agent works in s.Path(scope) ...
results, err := s.Commit(ctx, "idle") // merge onto the current head
if err != nil {
    return err
}
for _, r := range results {
    log.Printf("revision %s, siblings %v", r.Revision, r.Siblings)
}
err = s.Close(ctx) // final commit; removes the folder when everything is in
```

Without a session, commit changes directly with `Store.Commit` and read with
`Store.Collection(scope)`: `Read`, `Index`, `Log`, `Diff`, `Revert`,
`Conflicts` and `Maintain`.

Sub-packages:

- `memorytest`: the conformance suite for `Blobs`/`Heads` backends,
  including many sessions committing at once (run it with `-race`);
- `remote`: an HTTP handler that serves a store to sessions on other hosts,
  and the matching client.

## Guides

- [Sessions](docs/sessions.md): folders for agents, API-only sessions,
  commit, refresh, close and crash recovery.
- [Merge rules and strict mode](docs/merging.md): how concurrent commits
  merge (deprecated), strict mode with `ErrConflict`, versions, retrying and
  idempotent commits.
- [Notes and the index](docs/notes.md): the note format, the frontmatter
  subset, `MEMORY.md` and `Render`.
- [Limits and validation](docs/limits.md): size limits, forbidden paths and
  the secret scan.
- [Backends](docs/backends.md): Memory, Dir, objstore and SQL, and testing a
  backend of your own.
- [History and retention](docs/history.md): log, diff, revert, retention and
  garbage collection.
- [Remote sessions](docs/remote.md): serving a store over HTTP.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). The stored object formats carry a
version number from the start.
