---
title: Instrument HTTP handlers
weight: 10
summary: "Count and time HTTP requests by route template with bounded labels, serve /metrics, and get the route from http.ServeMux or your own router."
---

`Metrics.HTTPMiddleware` records three families for every request:

| Family | Type | Labels |
| ------ | ---- | ------ |
| `<ns>_http_requests_total` | counter | `route`, `method`, `code` |
| `<ns>_http_request_duration_seconds` | histogram | `route`, `method` |
| `<ns>_http_requests_in_flight` | gauge | |

`code` is the status class (`1xx` to `5xx`), so a handler that invents
status codes cannot add series. `method` is one of the nine standard
methods or `other`.

## Wiring

Wrap the `http.ServeMux` itself, and serve `/metrics` from a handler
that is not wrapped, ideally on an admin listener:

```go
m, err := metrics.New("shop")
if err != nil {
    return err
}

mux := http.NewServeMux()
mux.HandleFunc("GET /orders/{id}", getOrder)
mux.HandleFunc("POST /orders", placeOrder)

handler := requestID(accessLog(m.HTTPMiddleware(mux)))

admin := http.NewServeMux()
admin.Handle("GET /metrics", m.Handler())
```

`http.ServeMux` writes the matched pattern into the request it receives,
and the middleware reads it after the handler returned. Middleware that
replaces the request (`r.WithContext`, `r.Clone`) between the two hides
the pattern, and every request is counted as `unmatched`. Put such
middleware outside `HTTPMiddleware`, as above.

## Route labels

The default route label is the path part of `r.Pattern`:

| Pattern | Route label |
| ------- | ----------- |
| `GET /orders/{id}` | `/orders/{id}` |
| `POST api.example.com/orders` | `/orders` |
| `/static/` | `/static/` |
| (no match: 404, 405 or a redirect) | `unmatched` |

Labels are bounded: the first 128 distinct routes are kept
(`WithRouteLimit`), later ones become `other`. Values longer than 128
bytes, with control characters or invalid UTF-8, also become `other`.
A raw path is never used, so `/orders/1` and `/orders/2` share one
series.

For another router, pass a route function. It runs after the handler, so
it can read what the router stored on the request, through a holder the
outer middleware placed in the context:

```go
m, err := metrics.New("shop", metrics.WithRoute(func(r *http.Request) string {
    return routeTemplate(r) // "" when no route matched
}))
```

## Status, panics and streaming

- A handler that writes nothing is counted as `2xx`, since net/http then
  answers 200.
- Informational responses (`103 Early Hints`) are skipped; the final
  status counts.
- A handler that panics before writing a status is counted as `5xx`, and
  the panic carries on to your recovery middleware or net/http.
- The writer passed to the handler implements `http.Flusher` and
  `http.Hijacker` and unwraps for `http.NewResponseController`, so
  server-sent events and WebSocket upgrades keep working. A hijacked
  connection is counted as `1xx`; its duration is the time until the
  handler returned.

## Buckets

The duration histogram uses buckets from 5 ms to 30 s. Change them with:

```go
metrics.New("shop", metrics.WithBuckets(metrics.Buckets{
    HTTP: []float64{0.01, 0.05, 0.1, 0.5, 1, 5},
}))
```

## The /metrics handler

`Metrics.Handler` serves the registry in the text format, or OpenMetrics
when the scraper asks for it. A collector that fails is skipped and the
rest is still served; pass `WithLogger` to log the failure. Scrapes are
limited to 10 seconds and 4 at a time; `WithScrapeLimits(timeout, n)`
changes both, and a negative value removes a limit.
