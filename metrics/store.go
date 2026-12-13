package metrics

import (
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// StoreWriterWait records how long a store transaction waited for the
// single writer: it observes store_writer_wait_seconds. A negative d is
// recorded as 0.
func (m *Metrics) StoreWriterWait(d time.Duration) {
	if m == nil {
		return
	}
	m.writerWait.WithLabelValues().Observe(max(d, 0).Seconds())
}

// StoreTxBusyRetry counts one store transaction attempt that was retried
// because the database was busy: store_tx_busy_retries_total.
func (m *Metrics) StoreTxBusyRetry() {
	if m == nil {
		return
	}
	m.txBusyRetries.WithLabelValues().Inc()
}

// StoreTxInfo records what a store reports about one finished transaction:
// the time it waited for the writer and the number of attempts it took.
// It observes store_writer_wait_seconds and counts attempts-1 busy retries
// (none when attempts is below 2). Its signature matches the Wait and
// Attempts fields of the go-x sqlitedb TxInfo, so a store callback can
// call it without this module importing sqlitedb:
//
//	func(info sqlitedb.TxInfo) { m.StoreTxInfo(info.Wait, info.Attempts) }
//
// Combine it with [Metrics.StoreTx] to record the duration and result.
func (m *Metrics) StoreTxInfo(wait time.Duration, attempts int) {
	if m == nil {
		return
	}
	m.StoreWriterWait(wait)
	if attempts > 1 {
		m.txBusyRetries.WithLabelValues().Add(float64(attempts - 1))
	}
}

// RegisterStoreQueue exports store_writer_queue_depth, the number of
// transactions currently waiting for the single writer. depth is called at
// every scrape: it must be fast and safe for concurrent use. It returns an
// error wrapping a [prometheus.AlreadyRegisteredError] when it is called
// twice. A nil *Metrics or a nil depth does nothing.
func (m *Metrics) RegisterStoreQueue(depth func() int) error {
	if m == nil || depth == nil {
		return nil
	}
	g := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: m.namespace, Name: m.cfg.name("store_writer_queue_depth"),
		Help: "Store transactions currently waiting for the single writer.",
	}, func() float64 { return float64(depth()) })
	if err := m.reg.Register(g); err != nil {
		return fmt.Errorf("metrics: register store queue: %w", err)
	}
	return nil
}

// RegisterStoreSizes exports store_db_bytes and store_wal_bytes, the size
// of the database file and of its write-ahead log. sizes is called once per
// scrape and returns both sizes in bytes; it must be fast (a stat, or
// cached values) and safe for concurrent use. It returns an error wrapping
// a [prometheus.AlreadyRegisteredError] when it is called twice. A nil
// *Metrics or a nil sizes does nothing.
func (m *Metrics) RegisterStoreSizes(sizes func() (db, wal int64)) error {
	if m == nil || sizes == nil {
		return nil
	}
	c := &sizesCollector{
		sizes: sizes,
		db: prometheus.NewDesc(prometheus.BuildFQName(m.namespace, "", m.cfg.name("store_db_bytes")),
			"Size of the main database file.", nil, nil),
		wal: prometheus.NewDesc(prometheus.BuildFQName(m.namespace, "", m.cfg.name("store_wal_bytes")),
			"Size of the write-ahead log file.", nil, nil),
	}
	if err := m.reg.Register(c); err != nil {
		return fmt.Errorf("metrics: register store sizes: %w", err)
	}
	return nil
}

type sizesCollector struct {
	sizes   func() (db, wal int64)
	db, wal *prometheus.Desc
}

// Describe implements prometheus.Collector.
func (c *sizesCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.db
	ch <- c.wal
}

// Collect implements prometheus.Collector.
func (c *sizesCollector) Collect(ch chan<- prometheus.Metric) {
	db, wal := c.sizes()
	ch <- prometheus.MustNewConstMetric(c.db, prometheus.GaugeValue, float64(max(db, 0)))
	ch <- prometheus.MustNewConstMetric(c.wal, prometheus.GaugeValue, float64(max(wal, 0)))
}
