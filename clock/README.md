# clock

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/clock.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/clock)

An injectable time source that reports UTC, clocks for tests (frozen and
manually advanced, with timers), and helpers for storing instants as integer
microseconds. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/clock@latest
```

## Usage

Take a `clock.Clock` wherever code reads the time or waits:

```go
type Service struct{ clock clock.Clock }

svc := &Service{clock: clock.System()}   // production: wall clock, UTC
```

In tests, pass a `Fake` and move it. Timers from `After` fire when the
fake reaches their deadline, and `AwaitWaiters` waits until the code under
test is blocked on one, so tests need no sleeps:

```go
fake := clock.NewFake(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC))
go svc.retryLoop(ctx)                     // calls fake.After(5 * time.Second)

if err := fake.AwaitWaiters(ctx, 1); err != nil {
    t.Fatal(err)
}
fake.Advance(5 * time.Second)             // the retry runs now
```

Store instants in integer columns as Unix microseconds:

```go
n := clock.Micros(t)                      // int64, sortable
back := clock.FromMicros(n)               // back, in UTC
```

## Behavior

- **UTC everywhere**: `Real`, `Frozen` and `Fake` return UTC times from `Now` without
  a monotonic clock reading, so values compare, format and persist alike.
  Measure in-process durations with `time.Since` instead.
- **Clocks**: `System()` (the `Real` type) is the wall clock. `Frozen{At}`
  always reports `At` but runs timers on the wall clock, for golden output and
  demos. `Fake` moves only on `Advance` and `Set`.
- **Fake timers**: due timers fire in deadline order (creation order for equal
  deadlines) and receive their deadline. `After` with a duration of zero or
  less fires at once. Moving the clock back fires nothing.
- **Zero values**: the zero `Real`, `Frozen` and `Fake` are ready to use. All
  are safe for concurrent use.

Guides: [testing with a fake clock](docs/testing.md) and
[storing times](docs/storage.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
