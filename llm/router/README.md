# llm/router

Route LLM requests across providers. A `router.Router` is itself a
`core.Provider` that serves each request from an ordered set of candidates
and makes the hard parts of reliability safe:

- **Retry** with exponential backoff and jitter, honoring `Retry-After`.
- **Failover** to the next candidate on the failures that justify it, and
  **never replaying an ambiguous attempt** (one the provider may already have
  processed). A stream fails over only **before its first content event**.
- **Capability filter** from `core.Requirements`: candidates that lack a
  needed capability are skipped; unknown ones are kept with a note.
- **Health and cooldowns**: a failing candidate is left alone for a while, and
  an optional `Health` source (a quota poller, say) can take candidates out.
- **Limiter**: an optional client-side token bucket per candidate.
- **Strategies**: ordered with priorities, weighted, round robin, cheapest, or
  your own selector.
- **Decision**: every call records which candidates were tried or skipped and
  why, on success (through an observer) and on failure (inside the error).

It uses only the standard library, `llm/core`, `backoff` and `clock`.

## Install

```sh
go get github.com/aurimasniekis/go-x/llm/router
```

## Usage

```go
r, err := router.New(
    []router.Candidate{
        {Name: "claude", Provider: claude, Model: "claude-sonnet-5-5"},
        {Name: "gpt", Provider: openai, Model: "gpt-5", Priority: 1},
    },
    router.WithRetry(router.RetryPolicy{MaxAttempts: 3}),
    router.WithObserver(func(d router.Decision) { log.Printf("routed: %+v", d.Order) }),
)
if err != nil {
    return err
}

resp, err := r.Generate(ctx, req)           // or r.Stream(ctx, req)
if dec, ok := router.DecisionOf(err); ok {  // why did it fail?
    log.Printf("tried %d attempts, skipped %d", len(dec.Tried), len(dec.Skipped))
}
```

Wrap a single provider with retries only:

```go
p := core.Wrap(provider, router.Retry(router.RetryPolicy{MaxAttempts: 4}))
```

## Safety rules

| Situation | What the router does |
| --------- | -------------------- |
| Failure with `Executed` set (the provider may have done the work) | Returned as is: no retry, no failover. Opt in with `RetryPolicy.RetryAmbiguous` for idempotent requests. |
| Error that is not a `*core.Error` | Treated as ambiguous. |
| Stream fails before any part start, delta or stop | Retried or failed over; held-back start and usage events are dropped. |
| Stream fails after content reached the caller | Passed on as is, never retried. |
| `Retry-After` above `RetryPolicy.MaxRetryAfter` | No retry on that candidate; failover instead. |
| Caller's context ends | Stops at once with a canceled or timeout error. |

## Guides

- [Retry and failover](docs/retry-and-failover.md): the rules, the defaults and how to change them.
- [Selection, health and limits](docs/selection-health-and-limits.md): capabilities, strategies, cooldowns, health sources and the limiter.
- [Decisions and testing](docs/decisions-and-testing.md): reading a `Decision`, and testing code that uses a router.

Runnable examples are in [example_test.go](example_test.go) and on the docs
site's Examples page.
