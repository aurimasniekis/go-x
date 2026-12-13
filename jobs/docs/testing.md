---
title: Testing
weight: 40
summary: "Test handlers and retry schedules without sleeping: a fake Clock, the Observer and Wake."
---

Everything time-based goes through `jobs.Clock` (`Now` and `After`), the
shape of the `clock` module's clocks. A test passes a fake with `WithClock`
and `PeriodicClock` and moves it by hand.

1. Open a throwaway database (`sqlitedb/sqlitetest.Open`) and `jobs.Install` it.
2. Pass an `Observer` that forwards events to a channel; wait for
   `EventSucceeded`, `EventRetry` or `EventFailed` instead of sleeping.
3. After advancing the fake clock call `runner.Wake()`, so a loop that
   missed the timer re-checks at once.
4. Cancel the `Run` context in a cleanup and wait for `Run` to return.

`EventRetry.RetryAt` and `Runner.Get` show the exact schedule, so backoff
tests need no waiting. This module's own tests use this approach; see its
`helpers_test.go`.
