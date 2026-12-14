---
title: Consulting Jev from a router decision
weight: 40
summary: "How a model router's decision step can ask Jev which route to take, with a thresholded fallback; documentation only, no coupling."
---

A router that picks a model or a route per request makes a *decision*: which
of N routes fits, and how sure is it? That is the shape of a Jev Choice
question, and Jev is far cheaper and faster than asking a chat model to
classify. This guide sketches how a router's decision step could consult
Jev. The modules are not coupled: `llm/jev` does not import any router, and
the sketch defines the small interface it needs where it is used.

## A decider backed by Jev

```go
type Route string

const (
    Fast   Route = "fast"   // small, cheap model
    Strong Route = "strong" // large reasoning model
)

// decider is whatever the router's decision step looks like; define it where
// you consume it.
type decider interface {
    Decide(ctx context.Context, prompt string) (Route, bool, error)
}

type jevDecider struct {
    c         *jev.Client
    threshold float64
}

func (d jevDecider) Decide(ctx context.Context, prompt string) (Route, bool, error) {
    q := jev.Choice("route", "How hard is the task in the message?",
        jev.Opt(Fast, "simple lookups, rewrites, short answers"),
        jev.Opt(Strong, "multi-step reasoning, code changes, analysis"))
    res, err := d.c.Decide(ctx, jev.Text(prompt), q)
    if err != nil {
        return "", false, err
    }
    a, err := q.Answer(res)
    if err != nil {
        return "", false, err
    }
    // Act only when Jev is sure; otherwise let the router use its default.
    sure := a.Probability(a.Value) >= d.threshold && a.Confidence >= 0.5
    return a.Value, sure, nil
}
```

## Points to decide

- **Fallback.** When Jev errors, or is not sure, take the router's static
  default. A decision step must never be the reason a request fails: treat
  any error as "no opinion". With the short deadline below, `core.ErrTimeout`
  and `core.ErrCanceled` are the common ones, next to `core.ErrRateLimited`,
  `core.ErrOverloaded` and `core.ErrNetwork`. `llm/jev` retries safe failures
  itself; keep the decision's own deadline short (a few hundred
  milliseconds) so a slow decision does not delay the real call.
- **Batch the questions.** Ask every question the router has in one `Decide`
  (route, whether tools are needed, whether the prompt is sensitive): they
  run in parallel for about the cost of one.
- **Cost.** Jev bills input tokens only. The prompt is sent in full, so
  decide on a trimmed state (the last user message and a short summary) when
  prompts are long, and price calls with `Result.Cost` and your own price
  list.
- **Companion Noul.** A Choice always picks something. Add a Noul such as
  "does one of these routes clearly fit?" and treat a low probability as no
  opinion.
- **Do not log prompts at error level.** The state is sent to the vendor;
  confirm that is acceptable for the data before wiring this in.
