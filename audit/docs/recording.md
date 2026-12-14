---
title: Recording events
weight: 10
summary: "The event model, putting the actor and request metadata on the context, choosing outcomes and actions, details, and handling errors."
---

A [`Recorder`](../recorder.go) is the one hook application code calls to
audit an action. This page shows how to fill an
[`Event`](../event.go) and what the recorder adds.

## The event

| Field | Meaning | Filled by the recorder when empty |
| ----- | ------- | --------------------------------- |
| `ID` | Unique ID | A ULID for the event's time (`WithNewID` to change) |
| `Time` | When it happened, UTC | The clock (`WithNow`) |
| `Action` | What was done, `noun.verb` | Required |
| `Outcome` | `success`, `failure` or `denied` | `success` |
| `Reason` | Why it failed or was denied | |
| `Actor` | Who: kind, ID, name, and optional via, run, channel | The context's actor, else `anonymous` |
| `Target` | To what: kind, ID, name | |
| `Meta` | Request ID, correlation ID, IP, user agent, channel | Each empty field from the context |
| `Details` | Extra JSON-encodable facts | |

The struct tags define the event's JSON form, which the slog sink and the
conformance suite use as the wire format.

## Actor and request metadata on the context

Set them once per request, in middleware, and every event recorded under
the context carries them:

```go
func auditMeta(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        ip, _ := netip.ParseAddrPort(r.RemoteAddr)
        ctx := audit.WithMeta(r.Context(), audit.Meta{
            RequestID: r.Header.Get("X-Request-Id"),
            IP:        ip.Addr(),
            UserAgent: r.UserAgent(),
            Via:       "http",
        })
        next.ServeHTTP(w, r.WithContext(ctx))
    })
}
```

`WithMeta` merges: its non-empty fields replace those already on the
context and the rest are kept, so a request ID middleware and a client
address middleware can each add their part. Behind a proxy, take the client
address from your proxy-aware resolver rather than `RemoteAddr`.

Authentication calls `WithActor` once it knows the caller. Fields set on
the event itself always win, which is how you record a failed sign-in for a
user name that is not authenticated:

```go
rec.Record(ctx, audit.Event{
    Action:  "user.login",
    Outcome: audit.OutcomeFailure,
    Reason:  "invalid_password",
    Actor:   audit.Actor{Kind: audit.KindUser, Name: username},
})
```

An actor may also carry `Via` (how it reached the system, such as
`oauth`), `Run` (the run, session or job execution it acted in) and
`Channel` (the conversation or channel). They are plain optional strings
rather than a map, which keeps `Actor` comparable with `==`; they are
written as `actor.via`, `actor.run` and `actor.channel` (ECS:
`audit.actor.via`, `audit.actor.run`, `audit.actor.channel`) and capped like
other text fields. `Meta.Via` still names the request channel.

Background jobs use `audit.Actor{Kind: audit.KindSystem, ID: "<job name>"}`.

## Actions and outcomes

- Name actions `noun.verb` in lowercase: `user.login`, `token.create`,
  `project.member_add`. Keep the list small and stable; queries and alerts
  match on it. Spaces and control characters are refused.
- `OutcomeSuccess`: the action was done. `OutcomeFailure`: it was attempted
  and failed (wrong password, store error). `OutcomeDenied`: it was refused
  before it was attempted (authorization, rate limit). Put a short, stable
  code in `Reason` for the last two.

## Details

Details carry what the other fields cannot, such as the changed fields of
an update. They must encode as JSON. The recorder deep-copies the map,
including nested `map[string]any` and `[]any` values (the caller's data is
never changed, even by a filter that edits nested values in place; other
value types are shared), runs the filter from `WithDetailsFilter`,
and replaces details larger than `WithMaxDetailsBytes` (8 KiB by default)
with `{"_audit_truncated":N}` (`audit.TruncatedKey`; N is the original size), so a
huge payload never fails the action. Details that use that key themselves are
rejected with `ErrInvalidEvent`, so a reader can always tell the marker from
real details. The other text fields (`Reason`, the `Actor`, `Target` and `Meta`
fields, such as a copied `User-Agent`) are cut to 1 KiB each
(`WithMaxFieldBytes`), and an action longer than that is invalid. Never put secrets, tokens or passwords in details; a filter is a
safety net, not a reason to pass them:

```go
rec := audit.New(sink, audit.WithDetailsFilter(func(_ context.Context, d map[string]any) map[string]any {
    for k := range d {
        if strings.Contains(k, "password") || strings.Contains(k, "token") {
            d[k] = "[REDACTED]"
        }
    }
    return d
}))
```

## Errors: Record or Emit

`Record` returns an error wrapping `ErrInvalidEvent` for an event it
refuses, or the sink's error, wrapped. Decide per action whether a failed
audit write fails the action: for actions that must never happen unaudited
(granting access, reading secrets), return the error.

`Emit` records without an error result and reports failures to the logger
from `WithLogger`. Its method value fits hooks such as an
`func(context.Context, audit.Event)` field of another library. To adapt a
library with its own event type, convert inside a small function:

```go
session.WithAudit(func(ctx context.Context, e session.Event) {
    rec.Emit(ctx, audit.Event{
        Action: "session." + e.Type.String(),
        Actor:  audit.Actor{Kind: audit.KindUser, ID: e.UserID},
        Target: audit.Target{Kind: "session", ID: e.SessionID},
    })
})
```

## Testing code that audits

Give the code under test a recorder over a `MemorySink` and assert on
`sink.Events()`. Use `WithNow` and `WithNewID` for fixed times and IDs.
