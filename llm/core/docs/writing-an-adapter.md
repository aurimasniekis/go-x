---
title: Writing and testing an adapter
weight: 40
summary: "What a Provider must do, the helpers in core and core/sse, and how to run the conformance suite against a fake HTTP server."
---

A provider module implements `core.Provider` for one wire protocol. It
depends on this module only.

## Checklist

1. `Name()`, `Generate` and `Stream`; safe for concurrent use. Validate the
   request with `req.Validate()` first.
2. Take a base URL, an API key (or key function) and an `*http.Client`; keep
   no package-level state; log only to a `*slog.Logger` you were given.
3. Translate the request; record what you cannot carry as `Loss` values and
   call `core.CheckLosses(losses, req.AllowLosses)`.
4. Read streams with `sse.Events(body, max)` and map them to the event order
   in [errors-and-streaming.md](errors-and-streaming.md). Keep unknown
   events as `EventUnknown` and bodies in `Raw`.
5. Return `*core.Error`: `core.KindForStatus`, then refine by the provider's
   error type; `core.ParseRetryAfter` for the header; set `Executed` when
   the request may have been processed; run messages through `core.Scrub`
   with the API key. Map context cancellation to `ErrorKindCanceled` and
   deadlines to `ErrorKindTimeout`.
6. Report usage categories only when the provider sent them.

## Conformance

`coretest.Conformance` runs the same behavior suite on every adapter. You
provide a `Factory` that, for each `Scenario`, starts an `httptest.Server`
speaking your wire protocol and returns your provider pointed at it:

```go
func TestConformance(t *testing.T) {
    coretest.Conformance(t, func(t *testing.T, s coretest.Scenario) core.Provider {
        srv := httptest.NewServer(handlerFor(s)) // writes JSON or SSE for s
        t.Cleanup(srv.Close)
        return mypkg.New(mypkg.WithBaseURL(srv.URL), mypkg.WithAPIKey(s.APIKey))
    })
}
```

The suite checks text and tool-call replies (Generate and Stream), usage
reported and not reported, six error kinds with Retry-After, that the API
key never appears in an error, event order, cancellation of a stalled
stream, early stop and request validation. `coretest.FakeFor(scenario)` is
the reference behavior and `coretest.ValidateEvents` checks an event
sequence.

## Testing application code

`coretest.NewFake(steps...)` replays scripted responses, event streams and
errors and records every request (`Calls`). No network is involved.
