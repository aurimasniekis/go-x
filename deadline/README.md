# deadline

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/deadline.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/deadline)

Earliest-deadline scheduler loop: one timer for several named deadlines, woken early by a coalescing kick, with backoff after failed rounds.

## Install

```sh
go get github.com/aurimasniekis/go-x/deadline@latest
```

## Usage

A `Loop` sets one timer to the earliest deadline of its tasks, so nothing
polls. Each task says when it next has work and does what is due:

```go
var loop deadline.Loop // zero value: system clock, 1s..1m backoff, 1h idle cap

expiry := deadline.Task{
    Name: "expire",
    Next: func(ctx context.Context) (time.Time, error) { return store.NextExpiry(ctx) }, // zero: none
    Due:  func(ctx context.Context) (int, error) { return store.ExpireDue(ctx) },
}
reminders := deadline.Task{Name: "remind", Next: store.NextReminder, Due: store.SendReminders}

// After a commit that may have moved a deadline:
//     loop.Kick()
err := loop.Run(ctx, expiry, reminders) // returns when ctx ends
```

The first round runs at once. A round in which a task returns an error or
panics is retried after an exponential backoff instead of at the next
deadline. `Kicker` is the non-blocking, coalescing wake-up on its own, with
optional keys.

## Guides

- [Running a deadline loop](docs/loop.md): tasks, kicks, failures and backoff.
- [Testing with a fake clock](docs/testing.md): drive a loop without sleeping.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
