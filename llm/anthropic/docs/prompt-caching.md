---
title: Prompt caching
weight: 30
summary: "Cache breakpoints with core.Part.WithCache, TTL mapping and the normalization applied to meet API limits."
---

Mark a prefix as cacheable with `part.WithCache(core.CacheControl{TTL: ...})` on system parts, user content, images, documents, tool calls and tool results:

```go
req.System = []core.Part{core.Text(longInstructions).WithCache(core.CacheControl{})}
```

- A zero or 5 minute TTL is the default `ephemeral` breakpoint; one hour sends `ttl: "1h"`. Other TTLs are rounded (up to 5 minutes below, to one hour above) with an approximate loss.
- The API allows at most four breakpoints, counted in the order it processes them: system first, then messages. When there are more, the earliest are dropped (loss), since later ones cover longer prefixes.
- A one hour breakpoint may not follow a five minute one. It is lowered to five minutes (loss).
- Reasoning and sealed parts cannot carry a breakpoint; one set there is dropped (loss).
- Tool definitions cannot be marked through `core.Tool`; put the breakpoint on the first system part, which caches the tools before it as well.

Cache usage is reported in `Usage.CacheRead` and `Usage.CacheWrite`, and only when the API sends it.
