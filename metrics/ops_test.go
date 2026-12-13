package metrics_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/metrics"
	"github.com/aurimasniekis/go-x/metrics/metricstest"
)

var errUnique = errors.New("unique constraint failed")

func TestStoreTx(t *testing.T) {
	t.Parallel()
	m := newMetrics(t, metrics.WithNameLimit(3))
	m.StoreTx("users.create", 2*time.Millisecond, metrics.TxOK)
	m.StoreTx("users.create", 3*time.Millisecond, metrics.TxConflict)
	m.StoreTx("orders.place", time.Millisecond, metrics.TxResult("weird"))
	m.StoreTx("", time.Millisecond, metrics.TxOK)
	m.StoreTx("Bad Name", time.Millisecond, metrics.TxOK)
	m.StoreTx("third.name", time.Millisecond, metrics.TxOK)
	m.StoreTx("fourth.name", time.Millisecond, metrics.TxOK) // beyond the limit of 3

	tests := []struct {
		name, result string
		want         float64
	}{
		{"users.create", "ok", 1},
		{"users.create", "conflict", 1},
		{"orders.place", metrics.Other, 1},
		{"unnamed", "ok", 1},
		{"third.name", "ok", 1},
		{metrics.Other, "ok", 2},
	}
	for _, tt := range tests {
		if v := metricstest.Value(t, m.Registry(), "app_store_tx_total", "name", tt.name, "result", tt.result); v != tt.want {
			t.Errorf("store_tx_total{name=%q,result=%q} = %v, want %v", tt.name, tt.result, v, tt.want)
		}
	}
	if got := metricstest.Sum(t, m.Registry(), "app_store_tx_duration_seconds", "name", "users.create"); got < 0.0049 || got > 0.0051 {
		t.Errorf("duration sum = %v, want 0.005", got)
	}
}

func TestTxObserver(t *testing.T) {
	t.Parallel()
	classify := func(err error) metrics.TxResult {
		if errors.Is(err, errUnique) {
			return metrics.TxConstraint
		}
		return metrics.TxError
	}
	tests := []struct {
		name     string
		classify func(error) metrics.TxResult
		err      error
		want     string
	}{
		{"nil error", classify, nil, "ok"},
		{"canceled", classify, fmt.Errorf("query: %w", context.Canceled), "canceled"},
		{"deadline", classify, context.DeadlineExceeded, "timeout"},
		{"classified", classify, fmt.Errorf("insert: %w", errUnique), "constraint"},
		{"no classifier", nil, errUnique, "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMetrics(t)
			m.TxObserver(tt.classify)("users.create", time.Millisecond, tt.err)
			if v := metricstest.Value(t, m.Registry(), "app_store_tx_total", "result", tt.want); v != 1 {
				t.Errorf("store_tx_total{result=%q} = %v, want 1", tt.want, v)
			}
		})
	}
}

func TestJobRun(t *testing.T) {
	t.Parallel()
	m := newMetrics(t, metrics.WithNow(func() time.Time { return time.Unix(1_700_000_000, 500_000_000) }))
	m.JobRun("cleanup", time.Second, nil)
	m.JobRun("cleanup", 2*time.Second, errUnique)
	m.JobRun("cleanup", time.Second, context.Canceled)
	m.JobRun("report", time.Second, context.DeadlineExceeded)

	for _, tt := range []struct {
		job, result string
	}{{"cleanup", "ok"}, {"cleanup", "error"}, {"cleanup", "canceled"}, {"report", "timeout"}} {
		if v := metricstest.Value(t, m.Registry(), "app_job_runs_total", "job", tt.job, "result", tt.result); v != 1 {
			t.Errorf("job_runs_total{job=%q,result=%q} = %v, want 1", tt.job, tt.result, v)
		}
	}
	if v := metricstest.Value(t, m.Registry(), "app_job_last_success_timestamp_seconds", "job", "cleanup"); v != 1_700_000_000.5 {
		t.Errorf("last success = %v, want 1700000000.5", v)
	}
	if metricstest.Exists(t, m.Registry(), "app_job_last_success_timestamp_seconds", "job", "report") {
		t.Error("failed job got a last success timestamp")
	}
	if v := metricstest.Sum(t, m.Registry(), "app_job_duration_seconds", "job", "cleanup"); v != 4 {
		t.Errorf("duration sum = %v, want 4", v)
	}
}

func TestBackupRun(t *testing.T) {
	t.Parallel()
	m := newMetrics(t, metrics.WithNow(func() time.Time { return time.Unix(1_700_000_000, 0) }))
	if metricstest.Exists(t, m.Registry(), "app_backup_last_success_timestamp_seconds") {
		t.Error("backup families exported before the first run")
	}
	m.BackupRun(time.Minute, errUnique)
	if metricstest.Exists(t, m.Registry(), "app_backup_last_success_timestamp_seconds") {
		t.Error("failed backup set the last success timestamp")
	}
	m.BackupRun(2*time.Minute, nil)
	metricstest.Compare(t, m.Registry(), `
# HELP app_backup_last_success_timestamp_seconds End time of the last successful backup, in Unix seconds.
# TYPE app_backup_last_success_timestamp_seconds gauge
app_backup_last_success_timestamp_seconds 1.7e+09
# HELP app_backup_runs_total Backup runs by result.
# TYPE app_backup_runs_total counter
app_backup_runs_total{result="error"} 1
app_backup_runs_total{result="ok"} 1
`, "app_backup_last_success_timestamp_seconds", "app_backup_runs_total")
	if v := metricstest.Sum(t, m.Registry(), "app_backup_duration_seconds"); v != 180 {
		t.Errorf("duration sum = %v, want 180", v)
	}
}
