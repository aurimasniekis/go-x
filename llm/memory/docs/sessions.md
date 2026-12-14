---
title: Sessions
weight: 10
summary: "Give an agent a folder of plain files (or work through the API), then commit, refresh and close; crash recovery and wiring into an agent harness."
---

A `Session` is a working copy of one or more collections. It starts from each
collection's current head (its *base*). Changes are made locally, and
`Commit` merges them onto whatever the head has become (see
[merge rules](merging.md)). With a store built with `WithRejectStale`, it is
rejected with `ErrConflict` instead when a file the session changed has
changed since the session read it; see [Conflicts](#conflicts-strict-mode).

## Folder sessions

With `SessionSpec.Dir` set, each mount is checked out into
`Dir/<name>/` as ordinary files. An agent reads and writes them with its own
file tools and needs no git and no special client.

```go
s, err := store.OpenSession(ctx, memory.SessionSpec{
    ID:       "run-42",                  // names commits and conflict siblings
    Dir:      runDir + "/memory",        // must not exist, or be empty
    StateDir: runDir + "/state",         // outside the agent's reach
    Author:   "planner",
    Mounts: []memory.Mount{
        {Scope: memory.MustParseScope("project/demo/role/planner"), Write: true, Name: "role"},
        {Scope: memory.MustParseScope("project/demo")}, // read-only
    },
})
```

- A mount's folder name defaults to the scope's segments joined by ".".
- Read-only mounts are written with mode 0400. `Refresh` restores them, and
  `Write` and `Delete` return `ErrReadOnly`.
- Each mount gets a generated `MEMORY.md` index (mode 0400). Edits to it are
  ignored. Set `NoIndexFile` to skip it, and `Index` to change how it is
  rendered.
- The session's state (base revisions and the hash of each file) lives in
  `StateDir/<ID>.json`, outside the folder, so the agent cannot tamper with
  it.

The folder is scanned without following symbolic links. A symbolic link, a
special file or an executable file makes `Commit` fail with
`ErrForbiddenPath`, and a file over `MaxFileBytes` with `ErrTooLarge`.
Hidden files and directories (`.claude/`, `.git/`, editor scratch files,
...) are skipped and never committed. All folder I/O goes through
`os.Root`, so a link planted in the folder cannot redirect writes outside it.
A tree checked out from a repository (a remote one in particular) is
validated before it is written: paths must be clean, relative and not
hidden or harness configuration, and content must match its hash
(`ErrCorrupt` otherwise).

## API-only sessions

Without `Dir`, the session keeps its copy in memory. Hosts use `Read`,
`Write` (a `*Note`, written with `Note.Marshal`) and `Delete`:

```go
n, err := s.Read(scope, "user.md")
n.Body += "Prefers answers in English.\n"
err = s.Write(scope, n)
```

## Conflicts (strict mode)

With `WithRejectStale` on the store (the default mode merges and is
deprecated), `Commit` returns an error wrapping `ErrConflict` (a
`*ConflictError` with the head revision and the stale paths and versions)
when a file the session changed was changed or deleted in the collection
since the session read it. The commit is rejected as a whole; nothing was
written and the session's files are untouched. Redo the change on the current
version:

```go
for {
    _, err := s.Commit(ctx, "idle")
    ce, ok := errors.AsType[*memory.ConflictError](err)
    if !ok {
        return err
    }
    for _, c := range ce.Conflicts {
        cur, err := s.ReadHead(ctx, scope, c.Path) // the current version
        if err != nil {
            return err
        }
        cur.Body += "Prefers answers in English.\n" // redo the change
        if err := s.Write(scope, cur); err != nil {
            return err
        }
        if err := s.Resolve(ctx, scope, c.Path); err != nil {
            return err
        }
    }
}
```

`ReadHead` remembers the version it returned, and `Resolve` bases the file on
it. If the note changes again between the two, the next commit conflicts again
instead of overwriting that change, so the loop is safe with any number of
writers and ends when a commit goes through.

## Commit, refresh, close

- `Commit(ctx, reason)` scans each writable mount and commits what changed
  since the last sync. Then it brings the session up to date: files the
  session did not change are updated, new notes and conflict siblings
  appear, and `MEMORY.md` is rebuilt. It returns one `Result` per mount
  that had changes.
- A file the agent changes *while* a commit is in flight is left alone. The
  session records what it was made from, and the next commit merges it
  correctly.
- `Refresh(ctx)` pulls the current head without committing. Files the
  session has changed (in the folder, or with `Write` and `Delete` in an
  API-only session) are kept, and the next commit merges them against the
  content they were made from.
- `Close(ctx)` commits once more. It removes the folder and the state file
  only when nothing is left uncommitted. Otherwise it returns the error (or
  `ErrUncommitted`) and keeps both. Files a commit never takes (a hidden
  `.scratch.md`, `.claude/settings.json`) count as uncommitted too: `Close`
  names the first one and keeps the folder instead of deleting them with it.
  Remove them (or the folder) yourself when they are disposable.

When to commit is up to the host: when the agent goes idle, at the end of a
run, on a timer. A good default is a few seconds after the agent goes idle,
and once more when the run ends.

## Crash recovery

Every commit carries an idempotency key, `<ID>/<counter>`. Opening a
session whose state file and folder still exist *resumes* it:

1. it commits whatever the previous run left in the folder;
2. if the previous run had committed but crashed before recording the
   result, the store finds the key in the history and returns the earlier
   result instead of applying the changes twice. The session records what
   each commit contains in its state file before sending it, so it moves
   the folder to that revision as if the commit had just returned (conflict
   siblings appear, nothing is written twice) and then commits whatever
   changed since;
3. it refreshes the folder.

With `WithRejectStale`, step 1 can be rejected with `ErrConflict` (the
files in the folder changed in the collection meanwhile). `OpenSession`
then still returns the session, together with the `*ConflictError`, so
a caller that follows the retry loop above (`ReadHead`, redo, `Resolve`,
`Commit`) can finish the change; a plain `errors.Is(err, ErrConflict)` check
before using the session is all it takes. The versions `ReadHead` returned
are kept in the state file, so they survive a resume or a crash: a change
(or delete) that lands between `ReadHead` and `Resolve` still conflicts.

Open a given session ID in one place at a time. Two rare cases are worth
knowing:

- API-only sessions keep no record of a commit in flight, so a replayed
  commit is followed by a commit of what is left; when the replayed commit
  had written a conflict sibling, that can write a second one (`~id-2`)
  with the same content;
- the key search walks at most 1,000 revisions back from the head, so a
  session that resumes after more than 1,000 other commits landed can apply
  its last changes twice (usually as identical content, which is a no-op).

## Wiring into an agent harness

Point the harness's memory directory at the session folder of the writable
mount, `s.Path(scope)`. For Claude Code that is the `autoMemoryDirectory`
setting. The harness then reads `MEMORY.md` and writes one-fact notes as
usual. Commit when the run goes idle and close the session when it ends.

Remote agents, such as one in a container, can run the same session against
a `remote.Client` instead of a `*Store`; see [remote sessions](remote.md).
