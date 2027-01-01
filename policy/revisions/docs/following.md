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

The `policy/live` module polls a loader, swaps new values in and refuses a value
it has not confirmed recently. This loader connects the two; neither module
imports the other.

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

After a restored backup the loader hands over what the database now says. A
`Value` that kept running, for example because it follows through another
process, refuses it (`live.ErrSequenceRegressed` or
`live.ErrRevisionConflict`) and goes stale, until an activation with a higher
sequence. A new `Value` has nothing to compare with and takes it: activate the
right version [before followers start](versions.md#restoring-a-backup).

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
