// Package health serves liveness and readiness for HTTP services: named
// checks with timeouts, severities, caching and a shutdown state, JSON
// handlers, filesystem checks, and a probe for healthcheck commands.
//
// # Checks and readiness
//
// [New] returns a [Checker] in the starting state. Register checks with
// [Checker.Add]: each has a public name, a function and an optional
// timeout. A failing required check fails readiness; a failing optional
// check only degrades it. A check returns [Fail] or [Degrade] errors to
// attach a short public code ("disk_full") to the failure; the wrapped
// error is the detail.
//
// [Checker.MarkReady] ends startup; from then on [Checker.Evaluate] runs
// the checks concurrently, each bounded by its timeout, and caches the
// [Report] for a short TTL so an unauthenticated endpoint cannot multiply
// load on the dependencies. [Checker.MarkStopping] starts graceful
// shutdown: readiness reports stopping without running checks.
// [Checker.Snapshot] returns the last report without running anything,
// for metrics collectors, and [Checker.Run] keeps it fresh.
//
// A check that ignores its context is abandoned at its timeout and not
// started again until it returns, so a hung dependency cannot pile up
// goroutines. A panicking check is reported with [CodePanic].
//
// # HTTP
//
// [Checker.Liveness] answers 200 whenever the process can serve HTTP and
// runs no checks. [Checker.Readiness] answers the report with 200 when
// ready or degraded and 503 otherwise ([Checker.HTTPStatus],
// [WithDegradedStatus]), with error codes but without details.
// [Checker.Details] includes details; mount it behind authentication.
//
// # Built-in checks
//
// [DirWritable] writes, syncs and removes a probe file in a directory.
// [Flag] reports a code while a boolean is false. [WithCode] changes the
// code a built-in check reports. [DiskSpace] degrades readiness when free space falls below a reserve,
// using [StatDisk] (Linux and macOS).
//
// # Probe
//
// [Probe] and [Prober] send GET to a health URL and return nil for a 2xx
// answer: the body of a healthcheck subcommand in an image without curl.
//
// # Zero values and concurrency
//
// The zero Checker is not usable; call [New]. A Checker is safe for
// concurrent use, and its handlers may serve requests in parallel. The
// zero [Prober] is ready to use. [Report], [CheckResult] and [DiskUsage]
// are plain values.
package health
