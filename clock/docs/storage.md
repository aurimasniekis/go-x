---
title: Storing times
weight: 20
summary: "Why the clocks return UTC, and how to store instants as integer microseconds with Micros and FromMicros: precision, ordering, range and zones."
---

## UTC

Every clock in this module returns UTC. Times read back from storage, logs
and APIs then compare with `==` and format the same way on every machine,
whatever its time zone. Convert to a local zone only for display.

UTC times carry no monotonic clock reading. That is what you want for
timestamps you record or send, but not for measuring how long something
took inside one process: use `time.Now` and `time.Since` for that, which
are not affected by wall-clock jumps.

## Integer microseconds

Databases without a native timestamp type (SQLite in particular) store
instants well as an `INTEGER` of microseconds since the Unix epoch. The
values are compact, sort in time order and compare with plain integer
operators in SQL:

```go
_, err := db.ExecContext(ctx,
    "INSERT INTO events (id, created_us) VALUES (?, ?)",
    id, clock.Micros(c.Now()))

var us int64
err = row.Scan(&us)
created := clock.FromMicros(us) // UTC
```

Rules of [`Micros` and `FromMicros`](../micros.go):

- **Precision**: `Micros` rounds down to a whole microsecond, also before
  1970, so `FromMicros(Micros(t))` is the same instant as `t.Truncate(time.Microsecond)`, but `==` holds
  only for UTC values; use `Equal` otherwise.
  Truncate before comparing a stored value with one still in memory.
- **Zones**: `Micros` ignores the time's location; `FromMicros` always
  returns UTC.
- **Range**: every `int64` is a valid input to `FromMicros`, and
  `Micros(FromMicros(n)) == n`. `Micros` is undefined for times outside
  that range, roughly the years -290308 to 294247, which ordinary
  timestamps never reach.
- **Zero time**: `time.Time{}` (year 1) is a large negative number, not 0.
  Store a missing time as `NULL` rather than as the zero time.
