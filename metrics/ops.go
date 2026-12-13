package metrics

import (
	"context"
	"errors"
	"time"
)

// TxResult classifies the final outcome of a store transaction. Values
// outside the constants below are exported as [Other].
type TxResult string

// Store transaction results.
const (
	// TxOK means the transaction committed.
	TxOK TxResult = "ok"
	// TxBusy means the store stayed locked or overloaded after retries.
	TxBusy TxResult = "busy"
	// TxConflict means a concurrent change won (optimistic locking, a
	// serialization failure).
	TxConflict TxResult = "conflict"
	// TxConstraint means a constraint (unique, foreign key, check) failed.
	TxConstraint TxResult = "constraint"
	// TxNotFound means a row the transaction needed did not exist.
	TxNotFound TxResult = "not_found"
	// TxFull means the disk or a quota is full.
	TxFull TxResult = "full"
	// TxIO means an I/O error.
	TxIO TxResult = "io"
	// TxCorrupt means the store reported corruption.
	TxCorrupt TxResult = "corrupt"
	// TxCanceled means the context was canceled.
	TxCanceled TxResult = "canceled"
	// TxTimeout means the context deadline passed.
	TxTimeout TxResult = "timeout"
	// TxError is any other failure.
	TxError TxResult = "error"
)

// label returns r when it is a known result, and Other otherwise.
func (r TxResult) label() string {
	switch r {
	case TxOK, TxBusy, TxConflict, TxConstraint, TxNotFound, TxFull, TxIO, TxCorrupt, TxCanceled, TxTimeout, TxError:
		return string(r)
	default:
		return Other
	}
}

// unnamed is the name label of a transaction or job recorded with an empty
// name.
const unnamed = "unnamed"

// StoreTx records one store transaction: store_tx_total{name,result} and
// store_tx_duration_seconds{name}. name identifies the transaction in code,
// such as "users.create": lowercase letters, digits, '.', '_' and '-',
// starting with a letter. Other names, and names beyond [WithNameLimit],
// are exported as [Other]; an empty name as "unnamed". d is the whole
// transaction, retries included.
func (m *Metrics) StoreTx(name string, d time.Duration, result TxResult) {
	if m == nil {
		return
	}
	n := m.boundedName(m.txNames, name)
	m.txTotal.WithLabelValues(n, result.label()).Inc()
	m.txDuration.WithLabelValues(n).Observe(d.Seconds())
}

// TxObserver returns a function that records a transaction from its error,
// for stores that report each transaction as (name, duration, error). A nil
// error is [TxOK], [context.Canceled] is [TxCanceled] and
// [context.DeadlineExceeded] is [TxTimeout]; classify maps every other
// error, and a nil classify maps it to [TxError]. A nil *Metrics returns a
// function that does nothing.
func (m *Metrics) TxObserver(classify func(error) TxResult) func(name string, d time.Duration, err error) {
	return func(name string, d time.Duration, err error) {
		r := TxOK
		switch {
		case err == nil:
		case errors.Is(err, context.Canceled):
			r = TxCanceled
		case errors.Is(err, context.DeadlineExceeded):
			r = TxTimeout
		case classify != nil:
			r = classify(err)
		default:
			r = TxError
		}
		m.StoreTx(name, d, r)
	}
}

// JobRun records one run of a background job: job_runs_total{job,result},
// job_duration_seconds{job} and, when err is nil,
// job_last_success_timestamp_seconds{job} set to the current time (see
// [WithNow]). result is "ok" for a nil err, "canceled" for
// [context.Canceled], "timeout" for [context.DeadlineExceeded] and "error"
// otherwise. job follows the naming rules of [Metrics.StoreTx].
func (m *Metrics) JobRun(job string, d time.Duration, err error) {
	if m == nil {
		return
	}
	n := m.boundedName(m.jobNames, job)
	m.jobRuns.WithLabelValues(n, runResult(err)).Inc()
	m.jobDuration.WithLabelValues(n).Observe(d.Seconds())
	if err == nil {
		m.jobLastSuccess.WithLabelValues(n).Set(unixSeconds(m.cfg.now()))
	}
}

// BackupRun records one backup run: backup_runs_total{result},
// backup_duration_seconds and, when err is nil,
// backup_last_success_timestamp_seconds set to the current time (see
// [WithNow]). result follows [Metrics.JobRun]. Alert on the timestamp to
// catch backups that stopped running.
func (m *Metrics) BackupRun(d time.Duration, err error) {
	if m == nil {
		return
	}
	m.backupRuns.WithLabelValues(runResult(err)).Inc()
	m.backupDuration.WithLabelValues().Observe(d.Seconds())
	if err == nil {
		m.backupLastSuccess.WithLabelValues().Set(unixSeconds(m.cfg.now()))
	}
}

func (m *Metrics) boundedName(b *Bounded, name string) string {
	if name == "" {
		return unnamed
	}
	return b.Value(name)
}

// runResult classifies the error of a job or backup run.
func runResult(err error) string {
	switch {
	case err == nil:
		return string(TxOK)
	case errors.Is(err, context.Canceled):
		return string(TxCanceled)
	case errors.Is(err, context.DeadlineExceeded):
		return string(TxTimeout)
	default:
		return string(TxError)
	}
}

func unixSeconds(t time.Time) float64 {
	return float64(t.UnixNano()) / 1e9
}
