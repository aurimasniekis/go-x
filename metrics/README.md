# metrics

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/metrics.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/metrics)

The generic part of a service's Prometheus metrics, on
[client_golang](https://github.com/prometheus/client_golang): a private
registry with Go runtime, process, `build_info` and `ready` metrics, HTTP
middleware labeled by route template with bounded cardinality, store
transaction, writer, job, backup and health metrics, filesystem capacity
for named volumes, and a `metricstest` package for asserting values in tests.

## Install

```sh
go get github.com/aurimasniekis/go-x/metrics@latest
```

## Usage

```go
m, err := metrics.New("shop", metrics.WithBuildInfo(metrics.BuildInfo{
    Version: version, Revision: commit, // set by main's -X flags
}))
if err != nil {
    return err
}

mux := http.NewServeMux()
mux.HandleFunc("GET /orders/{id}", getOrder)

admin := http.NewServeMux()
admin.Handle("GET /metrics", m.Handler())

srv := &http.Server{Addr: ":8080", Handler: m.HTTPMiddleware(mux)}
m.SetReady(true)

// elsewhere in the service
m.StoreTx("orders.place", elapsed, metrics.TxOK)
m.JobRun("sessions.cleanup", elapsed, err)
```

Exposed families (with namespace `shop`):

| Family | Labels |
| ------ | ------ |
| `shop_build_info` | `version`, `revision`, `goversion` |
| `shop_ready` | |
| `shop_http_requests_total` | `route`, `method`, `code` (`2xx`, ...) |
| `shop_http_request_duration_seconds` | `route`, `method` |
| `shop_http_requests_in_flight` | |
| `shop_store_tx_total`, `shop_store_tx_duration_seconds` | `name`, `result` |
| `shop_store_writer_wait_seconds`, `shop_store_tx_busy_retries_total` | |
| `shop_store_writer_queue_depth`, `shop_store_db_bytes`, `shop_store_wal_bytes` | |
| `shop_storage_filesystem_size_bytes`, `shop_storage_filesystem_avail_bytes` | `volume` |
| `shop_job_runs_total`, `shop_job_duration_seconds`, `shop_job_last_success_timestamp_seconds` | `job`, `result` |
| `shop_backup_runs_total`, `shop_backup_duration_seconds`, `shop_backup_last_success_timestamp_seconds` | `result` |
| `shop_health_status`, `shop_health_check_status` | `status`, `check` |

Any family can be renamed with `WithMetricName` (for example `health_status`
to `readiness_state`). Plus `go_*`, `process_*` and `promhttp_metric_handler_*`. Families that
depend on events appear after the first event.

In tests:

```go
if v := metricstest.Value(t, m.Registry(), "shop_http_requests_total", "route", "/orders/{id}"); v != 1 {
    t.Errorf("requests = %v, want 1", v)
}
```

## Behavior

- **Private registry**: nothing is registered on the global default
  registry, so several `Metrics` can live in one process and tests run in
  parallel.
- **Bounded labels**: the route label is the matched `http.ServeMux`
  pattern's path (or what `WithRoute` returns), `unmatched` when nothing
  matched; after 128 distinct routes (`WithRouteLimit`) new ones become
  `other`. Transaction, job and check names are bounded the same way
  (`WithNameLimit`). Unknown methods, results and statuses become `other`.
- **Nil-safe**: a nil `*Metrics` turns every method into a no-op.
- **Scrapes**: a failing collector does not fail the scrape; scrapes are
  limited to 10 s and 4 at once (`WithScrapeLimits`).

## Guides

- [Instrument HTTP handlers](docs/http.md)
- [Service metrics: stores, jobs, backups, health and your own](docs/service-metrics.md)
- [Test metrics](docs/testing.md)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
