---
title: Test metrics
weight: 30
summary: "Assert metric values in tests with metricstest: values, sums, presence, whole expositions and lint, on a private registry per test."
---

Every `Metrics` has its own registry, so each test can create one and run
in parallel. Leave out the runtime collectors to keep expositions small and
use `WithNow` for exact durations and timestamps:

```go
m, err := metrics.New("app",
    metrics.WithoutRuntimeCollectors(),
    metrics.WithNow(clock.Now), // any func() time.Time
)
```

The `metricstest` package works on any `prometheus.Gatherer`, such as
`m.Registry()`.

## Values

`metricstest.Value` sums the series of a family whose labels include the
given pairs. Counters and gauges add their value, histograms and summaries
their sample count:

```go
handler.ServeHTTP(rec, req)

reg := m.Registry()
if v := metricstest.Value(t, reg, "app_http_requests_total", "route", "/orders/{id}", "code", "2xx"); v != 1 {
    t.Errorf("requests = %v, want 1", v)
}
if v := metricstest.Value(t, reg, "app_http_request_duration_seconds"); v != 1 {
    t.Errorf("observations = %v, want 1", v)
}
```

`metricstest.Sum` returns the sum of the observations of histograms and
summaries. `metricstest.Exists` tells a series set to 0 from a missing
one.

## Whole expositions

`metricstest.Compare` checks families against the text format, HELP and
TYPE lines included:

```go
metricstest.Compare(t, m.Registry(), `
# HELP app_ready 1 when the service is ready to serve traffic, 0 otherwise.
# TYPE app_ready gauge
app_ready 1
`, "app_ready")
```

## Lint

`metricstest.Lint` runs the Prometheus linter over every gathered metric
and reports problems such as a counter without the `_total` suffix or a
missing help text:

```go
metricstest.Lint(t, m.Registry())
```

Gathering errors and an odd number of label arguments stop the test
(`Fatal`); mismatches are reported with `Error`, so one test can check
several values.
