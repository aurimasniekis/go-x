---
title: "Service metrics: stores, jobs, backups, health and your own"
weight: 20
summary: "Record store transactions, background jobs, backups and health checks, register your own collectors and keep label values bounded."
---

Beyond HTTP, `Metrics` carries the families most services need. Each
appears in the exposition once its first event has been recorded.

## Build information and readiness

`<ns>_build_info` is always 1 and carries `version`, `revision` and
`goversion` labels. Pass the values your `main` was built with:

```go
var version, commit string // set with -ldflags "-X main.version=... -X main.commit=..."

m, err := metrics.New("shop", metrics.WithBuildInfo(metrics.BuildInfo{
    Version: version, Revision: commit,
}))
```

Empty fields fall back to the binary's embedded build information
(`runtime/debug.ReadBuildInfo`): the main module version (`dev` when
built from a checkout) and `vcs.revision` (`unknown` without one).

`<ns>_ready` is 0 until `SetReady(true)`; set it back to false when
shutdown begins.

## Store transactions

```go
start := time.Now()
err := store.Tx(ctx, func(tx *sql.Tx) error { ... })
m.StoreTx("orders.place", time.Since(start), classify(err))
```

or, when the store reports each transaction through a callback:

```go
store.OnTx(m.TxObserver(func(err error) metrics.TxResult {
    switch {
    case errors.Is(err, store.ErrBusy):
        return metrics.TxBusy
    case errors.Is(err, store.ErrConstraint):
        return metrics.TxConstraint
    default:
        return metrics.TxError
    }
}))
```

`TxObserver` maps a nil error to `ok`, `context.Canceled` to
`canceled` and `context.DeadlineExceeded` to `timeout` before calling
your classifier. This records `<ns>_store_tx_total{name,result}` and
`<ns>_store_tx_duration_seconds{name}`.

Names are code-defined identifiers such as `orders.place`: lowercase
letters, digits, `.`, `_` and `-`, starting with a letter. Anything else
becomes `other`, an empty name `unnamed`, and after 128 distinct names
(`WithNameLimit`) new ones become `other`.

### Writer wait, retries, queue and sizes

A store with a single writer can report what each transaction cost. The
methods take plain values, so this module does not import the store:

```go
store.OnTx(func(info sqlitedb.TxInfo) {
    m.StoreTxInfo(info.Wait, info.Attempts) // writer wait, attempts-1 busy retries
})
_ = m.RegisterStoreQueue(store.QueueDepth)  // func() int, read at each scrape
_ = m.RegisterStoreSizes(func() (db, wal int64) { return dbSize(), walSize() })
```

This adds `<ns>_store_writer_wait_seconds` (histogram, uses the StoreTx
buckets), `<ns>_store_tx_busy_retries_total`,
`<ns>_store_writer_queue_depth`, `<ns>_store_db_bytes` and
`<ns>_store_wal_bytes`. `StoreWriterWait(d)` and `StoreTxBusyRetry()`
record the two events one at a time. The queue and size sources run at
every scrape, so keep them fast.

## Filesystem capacity

```go
err := m.RegisterFilesystems(map[string]string{
    "data":    "/var/lib/shop",
    "backups": "/mnt/backups",
})
```

exports `<ns>_storage_filesystem_size_bytes{volume}` and
`<ns>_storage_filesystem_avail_bytes{volume}` for the filesystem holding
each path. Paths are never exported and volume names are bounded by
`WithNameLimit`. A path that cannot be read is skipped for that scrape
(and logged with `WithLogger`). The system call is statfs, available on
Linux; elsewhere the series are left out. Tests inject their own with
`WithStatfs`.

## Renaming built-in families

`WithMetricName(family, name)` exports a built-in family under another
name, for example to keep a dashboard that expects `readiness_state`:

```go
m, err := metrics.New("shop",
    metrics.WithMetricName("health_status", "readiness_state"))
```

Names are given without the namespace, which is still prefixed. Labels do
not change and the defaults stay as documented. `New` returns
`ErrInvalidOption` for an unknown family, an invalid name or two families
with the same name. The families are: `build_info`, `ready`,
`http_requests_total`, `http_request_duration_seconds`,
`http_requests_in_flight`, `store_tx_total`, `store_tx_duration_seconds`,
`store_tx_busy_retries_total`, `store_writer_wait_seconds`,
`store_writer_queue_depth`, `store_db_bytes`, `store_wal_bytes`,
`job_runs_total`, `job_duration_seconds`,
`job_last_success_timestamp_seconds`, `backup_runs_total`,
`backup_duration_seconds`, `backup_last_success_timestamp_seconds`,
`health_status`, `health_check_status`,
`storage_filesystem_size_bytes` and `storage_filesystem_avail_bytes`.

## Jobs and backups

```go
start := time.Now()
err := cleanupSessions(ctx)
m.JobRun("sessions.cleanup", time.Since(start), err)
```

`JobRun` records `<ns>_job_runs_total{job,result}`,
`<ns>_job_duration_seconds{job}` and, on success,
`<ns>_job_last_success_timestamp_seconds{job}`. `BackupRun(d, err)` does
the same for backups without a job label. Results are `ok`, `error`,
`canceled` and `timeout`. Alert on the timestamps, which catch a job that
stopped running as well as one that fails:

```yaml
- alert: BackupStale
  expr: time() - shop_backup_last_success_timestamp_seconds > 26 * 3600
```

## Health

`RegisterHealth` exports the cached state of a health checker at every
scrape. Convert your checker's snapshot; for the go-x health module:

```go
err := m.RegisterHealth(func() metrics.HealthReport {
    r := checker.Snapshot() // cached, never runs the checks
    out := metrics.HealthReport{Status: string(r.Status)}
    for _, c := range r.Checks {
        out.Checks = append(out.Checks, metrics.HealthCheck{Name: c.Name, Status: string(c.Status)})
    }
    return out
})
```

This gives `<ns>_health_status{status}` and
`<ns>_health_check_status{check,status}`, each 1 for the current status
and 0 for the other known ones.

## Your own metrics

Create collectors with the same namespace and register them:

```go
orders := prometheus.NewCounterVec(prometheus.CounterOpts{
    Namespace: m.Namespace(),
    Name:      "orders_total",
    Help:      "Orders placed by payment kind.",
}, []string{"payment"})
if err := m.Register(orders); err != nil {
    return err
}
```

Keep their label values bounded with the same helpers the built-in
families use:

```go
payments := metrics.NewEnum("card", "invoice")      // closed list
tenants := metrics.NewBounded(50, isTenantSlug)     // configured values, capped

orders.WithLabelValues(payments.Value(kind)).Inc()  // unknown kinds -> "other"
```

Libraries that take a `prometheus.Registerer` get `m.Registry()`.
