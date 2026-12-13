---
title: Usage, cost and capabilities
weight: 30
summary: "Unknown versus zero usage, exact cost in 1e-10 units with half-even rounding, supplying prices, and filtering models by required capabilities."
---

## Usage: unknown is not zero

`Usage` categories are `*int64`: nil means the provider did not report it.
`InputIncludesCache` and `OutputIncludesReasoning` record whether the
provider's input and output counts already contain the cache and reasoning
tokens (OpenAI, Gemini) or not (Anthropic). `Usage.UncachedInput()`
normalizes. Streams report usage cumulatively; `Usage.Merge` replaces
category by category.

## Cost

This module ships no prices: they go stale. Supply a `Pricing` (per million
tokens, as exact decimal strings) from your own configuration or a
provider's model listing (`ModelInfo.Pricing`).

```go
price := core.Pricing{Currency: "USD", Input: "3", Output: "15", CacheRead: "0.30"}
cost, err := price.Cost(resp.Usage) // Cost{Currency: "USD", Amount: ...}
fmt.Println(cost)                   // "0.021 USD"
```

`Cost.Amount` is an `int64` count of 1e-10 currency units (`core.CostUnit`
per whole unit), summed exactly and rounded once, half to even. Cache
rates default to the input rate; reasoning tokens are priced as output.
`Cost` fails with `ErrUnknownUsage` (input or output not reported),
`ErrUnpriced`, `ErrBadRate` or `ErrCostOverflow` instead of guessing.
`Cost.Add` sums costs of one currency.

## Capabilities

`core.Requirements(req)` lists what a request demonstrably needs (vision,
PDF, tools, structured output, reasoning, caching). `Capabilities` is
tri-state (`Yes`, `No`, `Unknown`); `Capabilities.Missing(required)`
returns what a model lacks and what cannot be confirmed. Skip candidates
with something missing; keep those with only unknowns. Streaming is not
derivable from a request: set it yourself when you will call Stream.
