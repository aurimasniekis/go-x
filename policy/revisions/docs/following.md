---
title: Following the active version
weight: 20
summary: "Load the active document into a running program, check only for changes, and wire it to policy/live."
---

## Load

`Load(ctx, name, have)` is for a program that keeps a parsed copy. Pass the
`Head` that came with the copy, the zero `Head` for none:

- `ErrUnchanged`: the sequence and the digest are still those of `have`. The
  content was not read.
- `ErrNotActive`: nothing has been activated.
- otherwise: the active revision and its head. Parse it, then remember the
  head.

A lower sequence, or the same one with another digest, is returned like any
other: it means the database went back, and the caller decides what to do.

Only a success or `ErrUnchanged` confirms the copy. Any other error leaves it
as old as it was: the program must stop relying on it once the last
confirmation is too old (`policy/live` does, after 1 minute by default).
Without that, a program that cannot reach its database keeps its old rules
forever.

A database file that is replaced or deleted while the program has it open is
not noticed: the program goes on reading the old file and confirming what is in
it. See [restoring a backup](versions.md).

A program without the database follows over HTTP: see
[distributing versions](distribution.md).

The store does not push changes. Poll, and if you want it sooner,
publish a hint after `Activate` returns (or after your transaction commits) with
whatever you use: a channel, server-sent events, a message bus. A lost hint must
cost only the delay until the next poll.

## With policy/live

`policy/live` polls a loader, swaps new values in and refuses a value it has not
confirmed recently. A `Live` connects it to one document of this module.

```go
type Rules struct {
    Allow []string `json:"allow"`
}

// parse refuses what is not plainly a set of rules: a misspelled field is an
// error, not a rule that is silently lost.
func parse(content []byte) (Rules, error) {
    dec := json.NewDecoder(bytes.NewReader(content))
    dec.DisallowUnknownFields()
    var r *Rules
    if err := dec.Decode(&r); err != nil {
        return Rules{}, err
    }
    if r == nil {
        return Rules{}, errors.New("rules: null")
    }
    if _, err := dec.Token(); !errors.Is(err, io.EOF) {
        return Rules{}, errors.New("rules: data after the document")
    }
    return *r, nil
}

// The same check decides what may be activated and what may be loaded. Check
// again when loading: whoever can write the database can skip activation.
func validate(_ context.Context, _ string, content []byte) error {
    _, err := parse(content)
    return err
}

// compile turns a document into what the program reads.
func compile(_ context.Context, _ string, content []byte) (Rules, error) {
    return parse(content)
}

func follow(ctx context.Context, store *revisions.Store, target revisions.Target) (*revisions.Live[Rules], error) {
    doc, err := revisions.NewLive(store, "rules", compile, revisions.WithFollowerID("gateway-1"))
    if err != nil {
        return nil, err
    }
    go func() { _ = doc.Run(ctx, target) }()
    return doc, nil
}
```

Readers use `doc.Value()`: `Get` for the current rules, `GetFresh` before the
first request and after an activation in the same process (`GetFresh(ctx, 0)`).
Do not call its `Run`: `doc.Run` does. Activate with `doc.Validate`, so that the
same check decides what may be activated and what may be loaded.

In a process without the database, pass a `*revisions.Client` and leave
`WithFollowerID` out: see [distributing versions](distribution.md). An
application that never asks `Converged` gives `WithoutReports`.

With `WithWait`, keep **twice the wait plus the load interval below the maximum
age**. A value that only waits for news is confirmed once per wait and interval,
and its age counts from the start of the wait that confirmed it. With the default
interval, a quarter of the maximum age, the wait must be below three eighths of
it (22 seconds for 1 minute), and `NewLive` checks that. With your own
`live.WithInterval` it cannot see the length and checks only that twice the wait
is below the maximum age. The load timeout of `policy/live` must be longer than
the wait: `NewLive` sets it to the wait plus 10 seconds, and one of your own is
not checked.

A `Live` is one document. Documents that must change together belong in one, or
see below.

### The target

`Target.Invalidate` makes everything that was decided under an older revision be
decided again. `Target.Pending` counts what still runs under such a decision:
return 0 if nothing outlives a decision. Several `Live` values may share one
target. Its `Pending` then counts for all of them, so open work under one
document can delay the `Done` of another.

A decision that is under way while `Invalidate` runs is easy to miss: it read
`Get` before the swap and records its result after `Invalidate` returned, so
`Pending` does not count it and the report says done while it runs under the old
revision. Make it again, for example with a generation number:

```go
type gate struct {
    mu  sync.Mutex
    gen uint64 // raised by Invalidate
    // open holds the generation each open flow was decided in.
    open map[string]uint64
}

func (g *gate) invalidate() {
    g.mu.Lock()
    defer g.mu.Unlock()
    g.gen++ // and see that every flow of an older one is decided again
}

func (g *gate) pending() (n int) {
    g.mu.Lock()
    defer g.mu.Unlock()
    for _, gen := range g.open {
        if gen < g.gen {
            n++
        }
    }
    return n
}

func (g *gate) decide(flow string, doc *revisions.Live[Rules], allowed func(Rules) bool) (bool, error) {
    for {
        g.mu.Lock()
        gen := g.gen // before Get
        g.mu.Unlock()
        rules, err := doc.Value().Get()
        if err != nil {
            return false, err
        }
        ok := allowed(rules.Value)
        g.mu.Lock()
        if gen != g.gen { // Invalidate ran meanwhile
            g.mu.Unlock()
            continue
        }
        if ok {
            g.open[flow] = gen
        } else {
            delete(g.open, flow)
        }
        g.mu.Unlock()
        return ok, nil
    }
}
```

The order is fixed:

1. load and compile; on an error nothing changes,
2. swap the value: `Get` returns the new revision from here on,
3. `Invalidate`,
4. count it as applied (`doc.Applied()`),
5. report it, reading what is applied before `Pending`.

Until `Invalidate` returns, the revision is not reported as applied and no later
one is passed to it. One that never returns leaves the process *Behind* for
good. A panic in `Invalidate` or `Pending` is not recovered and ends the
process. A `Pending` that never returns stops the reports and keeps `doc.Run`
from returning. A callback of your own on `doc.Value().OnChange` must not block
either: it can keep `Invalidate` from being called. A panic in `compile` during a load is recovered by `policy/live` and
counts as a failed load; in `Validate` it reaches the caller.

### What to expect

- **A document that does not compile stops traffic after the maximum age.** The
  old revision is served until then, and the report says "the active revision
  was refused". This also holds for an older program that cannot compile what a
  newer one can: the new document may be the one that revokes something.
- **An empty or blank document is always refused**, so that a lost field cannot
  become "no rules". To lift a restriction, publish a document that says so.
- **A power cut can undo an activation**, an emergency one included, with the
  default `synchronous=NORMAL` of `sqlitedb`. Open this database with
  `sqlitedb.WithSynchronous(sqlitedb.SynchronousFull)`: see
  [power loss](versions.md).

The report never holds the text of an error, which can name hosts or quote the
document: it is one of three fixed texts. The error itself is in
`doc.Value().Status().LastError`.

### Restored backups

After a restored backup a `Store` hands over what the database now says. A
`Value` that kept running, for example because it follows through another
process, refuses it (`live.ErrSequenceRegressed` or
`live.ErrRevisionConflict`) and goes stale, until an activation with a higher
sequence. A new `Value` has nothing to compare with and takes it: activate the
right version [before followers start](versions.md#restoring-a-backup).

A `Client` refuses it itself. The report then says "the source went back".

### Your own loader

Write the loader yourself only for what `Live` does not cover, such as a value
made of several documents. This one does what `Live` does with a `Store`:

```go
// loader makes the loader of one live.Value: give each Value its own.
func loader(store *revisions.Store, name string) live.Loader[Rules] {
    var held revisions.Head // of the snapshot the Value holds
    return func(ctx context.Context, have uint64) (live.Snapshot[Rules], error) {
        var none live.Snapshot[Rules]
        var known revisions.Head
        if held.Sequence == have {
            known = held
        }
        r, head, err := store.Load(ctx, name, known)
        if errors.Is(err, revisions.ErrUnchanged) {
            return none, live.ErrUnchanged // not wrapped
        }
        if err != nil {
            return none, err
        }
        rules, err := parse(r.Content)
        if err != nil {
            return none, err // the current value is kept
        }
        // The Value takes a higher sequence and refuses anything else that
        // differs. Remember only what it takes, or the next poll would
        // confirm a document it does not hold.
        if head.Sequence > have {
            held = head
        }
        return live.Snapshot[Rules]{Value: rules, Revision: r.Digest, Sequence: head.Sequence}, nil
    }
}
```

Then build the value and run it; after an activation in the same process,
`Kick` it:

```go
value, err := live.New(loader(store, "rules"))
if err != nil {
    return err
}
go func() { _ = value.Run(ctx) }()

// later, after store.Activate succeeded:
value.Kick()
```

## Several names as one value

Read them in one read transaction, so they belong to one moment. Each sequence
only grows, so their sum grows with every activation of any of them and can
order the set:

```go
func loadSet(ctx context.Context, db *sqlitedb.DB, store *revisions.Store, names []string) (docs [][]byte, sequence uint64, err error) {
    err = db.ReadTx(ctx, "rules.load", func(tx *sqlitedb.Tx) error {
        docs, sequence = nil, 0 // the function can run again
        for _, name := range names {
            r, head, err := store.ActiveTx(ctx, tx, name)
            if err != nil {
                return err
            }
            docs, sequence = append(docs, r.Content), sequence+head.Sequence
        }
        return nil
    })
    return docs, sequence, err
}
```

This reads every document on every poll. If that is too much, keep the set in
one document. Changing which names are in the set breaks the order of the sum:
restart the followers then. After a restored backup, activate all names of the
set in one transaction.
