// Package metrics is the generic part of a service's Prometheus metrics,
// built on github.com/prometheus/client_golang.
//
// [New] creates a [Metrics] for one namespace: a private registry (never
// the global default one) with the Go runtime and process collectors, a
// build_info gauge and a ready gauge. On top of it:
//
//   - [Metrics.HTTPMiddleware] counts requests, measures their duration
//     and tracks the requests in flight, labeled by route template,
//     method and status class;
//   - [Metrics.StoreTx] and [Metrics.TxObserver] record store
//     transactions, [Metrics.JobRun] background jobs and
//     [Metrics.BackupRun] backups;
//   - [Metrics.StoreTxInfo], [Metrics.RegisterStoreQueue] and
//     [Metrics.RegisterStoreSizes] add the store's writer wait, busy
//     retries, queue depth and file sizes, and [Metrics.RegisterFilesystems]
//     the capacity of named volumes;
//   - [WithMetricName] renames a built-in family;
//   - [Metrics.RegisterHealth] exports the state of a health checker;
//   - [Metrics.Register] adds the service's own collectors and
//     [Metrics.Handler] serves everything on /metrics.
//
// Label values never grow without bound: routes and names are bounded by
// [Bounded], closed lists by [Enum], and every refused value becomes
// [Other]. Raw paths, query strings and client addresses are never used.
//
// The metricstest subpackage reads values from a registry in tests.
//
// # Zero values and concurrency
//
// Use [New]; the zero Metrics is not usable. A nil *Metrics is: every
// method is a no-op, so metrics can be optional. Metrics, [Bounded] and
// [Enum] are safe for concurrent use.
package metrics
