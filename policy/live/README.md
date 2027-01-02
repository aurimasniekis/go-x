# policy/live

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/policy/live.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/policy/live)

Hold the current version of a loaded value: atomic swap, periodic and hinted
refresh, and refusal to serve it when too old. The value can be anything that
is loaded from elsewhere and replaced as a whole: rules, role grants, feature
flags, a price table.

## Install

```sh
go get github.com/aurimasniekis/go-x/policy/live@latest
```

## Usage

A loader returns the current snapshot with a sequence number that grows with
every new version, or `ErrUnchanged` if the sequence is still the one it was
given:

```go
load := func(ctx context.Context, have uint64) (live.Snapshot[Flags], error) {
    sequence, err := store.Sequence(ctx)
    if err != nil {
        return live.Snapshot[Flags]{}, err
    }
    if sequence == have {
        return live.Snapshot[Flags]{}, live.ErrUnchanged
    }

    return store.Load(ctx) // value, revision and sequence, read together
}

value, err := live.New(load)
if err != nil {
    return err
}
go func() { _ = value.Run(ctx) }() // refresh until ctx is done

// On every operation:
snapshot, err := value.Get() // ErrNotLoaded or ErrStale: refuse
if err != nil {
    return err
}
use(snapshot.Value)
```

- `Get` takes no lock and never calls the loader. It serves a snapshot only
  if a load confirmed it within the maximum age, **1 minute** by default.
- `GetFresh(ctx, maxAge)` demands a stricter age for one operation and loads
  synchronously if needed; `GetFresh(ctx, 0)` always asks the source.
- `Kick` passes on a hint that the source changed. Without hints a change is
  picked up at the next interval (a quarter of the maximum age).
- A failed load, or one that returns an older or equal sequence, never
  replaces the current value.
- Once a snapshot is found too old it stays stale until the next confirmation.
- `OnChange` reports swaps; `Status` reports the revision, sequence, last
  confirmation and last error.
- `MaxAge` returns the maximum age, for code that has to
  [look again in time](docs/freshness.md#the-age-for-code-that-uses-the-value).

## Guides

- [Freshness](docs/freshness.md): choose the maximum age, demand more for one
  operation, report convergence, and what the age does not guarantee.
- [Loaders](docs/loaders.md): write a loader, send hints, and recover a source
  whose sequence went back.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
