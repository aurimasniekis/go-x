---
title: Playground handler
weight: 50
summary: "An HTTP handler for trying policies: routes, bounds and what is not promised."
---

[playground](../playground/handler.go) is an `http.Handler` for an authoring
page or a tool: it compiles the policies of a request and evaluates them. It has
no user interface.

```go
handler, err := playground.New(
    playground.WithObligationType("credential.use", credentialSchema, policy.Repeat),
)
mux.Handle("/playground/", http.StripPrefix("/playground", requireLogin(handler)))
```

The handler does **not** authenticate. Put it behind the application's own
login: anyone who reaches it can make the process do work, and the declarations
given to it show in its error messages and answers. An instance without a login
can be used by anyone who can reach it.

Pages of other sites are kept out only by the required JSON content type: a
browser asks first (a CORS preflight), and the handler does not answer. That
holds only while the application adds no permissive CORS policy to this route.

## Routes

All take `POST` with `Content-Type: application/json`.

| Route | Request members | Answer |
| --- | --- | --- |
| `/validate` | `set`, schema | `revision` |
| `/evaluate` | `set`, schema, `input`, `now` | `revision`, `decision` |
| `/explain` | as evaluate | and `trace` |
| `/test` | `set`, schema, `suite` | `revision`, `report` |
| `/compare` | `before`, `after`, schema, `suite` | `comparison` |

"schema" is either `schema`, in the form `ParseSchema` reads, or
`"dynamic": true`. A policy is a JSON object or a string of YAML. `suite` is a
test file in JSON.

```json
{
  "schema": {"type": "object", "fields": {"role": {"type": "string"}}},
  "input": {"role": "admin"},
  "set": {"layers": [{"name": "main", "mode": "grant", "policies": [
    "apiVersion: policy/v1\nid: access\nrules: [{id: a, when: role == 'admin', result: {effect: allow}}]"
  ]}]}
}
```

An answer without a result has `error` with a `code` and a `message`, and no
`decision`:

| Status | Codes |
| --- | --- |
| 200 | `invalid_input`, `indeterminate`: what the policies do with this input |
| 400, 415 | `bad_request` |
| 413 | `request_too_large` |
| 422 | `invalid_policy`, `invalid_schema`, `invalid_suite`, `too_many_rules`, `too_many_cases`, `response_too_large` |
| 429 | `busy` |
| 500 | `internal`: the message says nothing about the cause |
| 503 | `deadline` |

With `invalid_input` or `indeterminate` the answer still has `revision`, and
explain has its `trace`, whose `error` is set.

The JSON only grows: later versions add fields and codes. A client ignores
fields it does not know. Empty lists and objects are left out, so it treats a
missing list as empty; `comparison` for equal sets is just `total` and
`different`.

The router's own answers for another path (404) or method (405) are plain text.

## What it cannot reach

The handler builds its own engine and accepts no `*policy.Engine`, so a request
cannot call a function of the application. It gets declarations of obligation
and result types, and `WithStandardFunctions` enables the pure standard
functions. It stores nothing, calls no observer, reads no request header other
than `Content-Type`, sets no cookie and starts no connection, file access or log.

Declare the same types and functions as the real engine, or a policy can pass in
the playground and fail in the application, or the other way round. Its limits
are tighter too.

## Bounds

| Bound | Default | Option |
| --- | --- | --- |
| request body | 64 KiB | `WithMaxRequestBytes` |
| response body | 1 MiB | `WithMaxResponseBytes` |
| rules and defaults of a set (a policy counts at least one) | 200 | `WithMaxRules` |
| cases of a test or comparison | 50 | `WithMaxCases` |
| requests worked on at once | 2 | `WithMaxConcurrent` |
| time of one request | 2 s | `WithTimeout` |

Policies and input have the limits of `DefaultLimits`, changed by `WithLimits`:

| Limit | Playground | Engine |
| --- | --- | --- |
| source of one expression | 1024 bytes | 4096 |
| syntax nodes of one expression | 200 | 500 |
| rules of one policy | 50 | 200 |
| canonical form of a set | 64 KiB | 1 MiB |
| static steps of a set | 200,000 | 2,000,000 |
| items of a list | 100 | 1000 |
| nesting of the input | 8 | 16 |
| bytes of a string | 1024 | 4096 |
| input bytes | 16 KiB | 1 MiB |

The limit on strings is a default: a `max_length` in the request's schema
raises it for that field. Input bytes and static steps still bound what such a
string can cost.

The tests send hostile requests of several shapes, among them ranges, nested
loops, growing concatenations, many patterns, and results or traces that repeat
the input. Each is refused or answered with under 128 MiB allocated in total.
`BenchmarkHostile` times an accepted one.

## What is not promised

- **No hard time limit.** The deadline is checked between policies, rules and
  cases. One expression, and reading one document, runs to its end; the limits
  above keep each small, but they are not a time bound.
- **No exact memory limit.** What the tests measure are the shapes they send.
  The process still spends memory for each request it works on, so keep
  `WithMaxConcurrent` low and raise limits with care.
- **Slow clients.** Set `ReadTimeout` and `WriteTimeout` on the server: the
  handler reads the body before it counts the request as running.
- **Not a sandbox.** For people you do not trust at all, run it in a separate
  process with its own memory and CPU limits.
