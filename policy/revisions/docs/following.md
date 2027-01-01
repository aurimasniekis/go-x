---
title: Following the active version
weight: 20
summary: "Load the active document into a running program, check only for changes, and wire it to policy/live."
---

## Load

`Load(ctx, name, have)` is for a program that keeps a parsed copy. Pass the
sequence of the copy, 0 for none:

- `ErrUnchanged`: the sequence is still `have`. The content was not read.
- `ErrNotActive`: nothing has been activated.
- otherwise: the active revision and its head. Parse it, then remember
  `head.Sequence`.

A sequence lower than `have` is returned like any other: it means the database
went back, and the caller decides what to do.

The store does not tell anyone about a change. Poll, and if you want it sooner,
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

func parse(content []byte) (Rules, error) {
    var r Rules
    err := json.Unmarshal(content, &r)
    return r, err
}

// The same check decides what may be activated and what may be loaded.
func validate(_ context.Context, _ string, content []byte) error {
    _, err := parse(content)
    return err
}

func loader(store *revisions.Store, name string) live.Loader[Rules] {
    return func(ctx context.Context, have uint64) (live.Snapshot[Rules], error) {
        var none live.Snapshot[Rules]
        r, head, err := store.Load(ctx, name, have)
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
restart the followers then.
