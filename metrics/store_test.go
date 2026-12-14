package metrics_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/aurimasniekis/go-x/metrics"
	"github.com/aurimasniekis/go-x/metrics/metricstest"
)

func TestStoreTxInfo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		wait     time.Duration
		attempts int
		retries  float64
		waitSum  float64
	}{
		{"first attempt", 2 * time.Millisecond, 1, 0, 0.002},
		{"retried", 4 * time.Millisecond, 3, 2, 0.004},
		{"zero attempts", 0, 0, 0, 0},
		{"negative wait", -time.Second, 2, 1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMetrics(t)
			m.StoreTxInfo(tt.wait, tt.attempts)
			if got := metricstest.Value(t, m.Registry(), "app_store_tx_busy_retries_total"); got != tt.retries {
				t.Errorf("retries = %v, want %v", got, tt.retries)
			}
			if got := metricstest.Sum(t, m.Registry(), "app_store_writer_wait_seconds"); got < tt.waitSum-1e-9 || got > tt.waitSum+1e-9 {
				t.Errorf("wait sum = %v, want %v", got, tt.waitSum)
			}
		})
	}
}

func TestStoreWriterAndRetry(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	m.StoreWriterWait(time.Millisecond)
	m.StoreTxBusyRetry()
	m.StoreTxBusyRetry()
	if got := metricstest.Value(t, m.Registry(), "app_store_tx_busy_retries_total"); got != 2 {
		t.Errorf("retries = %v, want 2", got)
	}
	if !metricstest.Exists(t, m.Registry(), "app_store_writer_wait_seconds") {
		t.Error("writer wait family missing")
	}
}

func TestStoreQueueAndSizes(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	depth := 3
	if err := m.RegisterStoreQueue(func() int { return depth }); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterStoreSizes(func() (int64, int64) { return 4096, -1 }); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]float64{
		"app_store_writer_queue_depth": 3,
		"app_store_db_bytes":           4096,
		"app_store_wal_bytes":          0,
	} {
		if got := metricstest.Value(t, m.Registry(), name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	depth = 0
	if got := metricstest.Value(t, m.Registry(), "app_store_writer_queue_depth"); got != 0 {
		t.Errorf("queue depth = %v after drain, want 0", got)
	}
	metricstest.Lint(t, m.Registry())

	var are prometheus.AlreadyRegisteredError
	if err := m.RegisterStoreQueue(func() int { return 0 }); !errors.As(err, &are) {
		t.Errorf("second RegisterStoreQueue = %v, want AlreadyRegisteredError", err)
	}
	if err := m.RegisterStoreSizes(func() (int64, int64) { return 0, 0 }); !errors.As(err, &are) {
		t.Errorf("second RegisterStoreSizes = %v, want AlreadyRegisteredError", err)
	}
}

func TestStoreNilReceiverAndSources(t *testing.T) {
	t.Parallel()
	var nilM *metrics.Metrics
	nilM.StoreWriterWait(time.Second)
	nilM.StoreTxBusyRetry()
	nilM.StoreTxInfo(time.Second, 3)
	m := newMetrics(t)
	for name, err := range map[string]error{
		"nil receiver queue":      nilM.RegisterStoreQueue(func() int { return 0 }),
		"nil receiver sizes":      nilM.RegisterStoreSizes(func() (int64, int64) { return 0, 0 }),
		"nil receiver filesystem": nilM.RegisterFilesystems(map[string]string{"a": "/"}),
		"nil queue":               m.RegisterStoreQueue(nil),
		"nil sizes":               m.RegisterStoreSizes(nil),
		"no volumes":              m.RegisterFilesystems(nil),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if metricstest.Exists(t, m.Registry(), "app_store_db_bytes") {
		t.Error("nil source registered a family")
	}
}

func TestRegisterFilesystems(t *testing.T) {
	t.Parallel()
	stats := map[string]metrics.FilesystemStats{
		"/srv/data":    {Size: 1000, Avail: 400},
		"/srv/backups": {Size: 5000, Avail: 5000},
	}
	statfs := func(path string) (metrics.FilesystemStats, error) {
		st, ok := stats[path]
		if !ok {
			return metrics.FilesystemStats{}, errors.New("no such path")
		}
		return st, nil
	}
	var logs bytes.Buffer
	m := newMetrics(t, metrics.WithStatfs(statfs), metrics.WithStatfs(nil),
		metrics.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	err := m.RegisterFilesystems(map[string]string{
		"data": "/srv/data", "backups": "/srv/backups", "gone": "/srv/gone",
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		metric, volume string
		want           float64
	}{
		{"app_storage_filesystem_size_bytes", "data", 1000},
		{"app_storage_filesystem_avail_bytes", "data", 400},
		{"app_storage_filesystem_size_bytes", "backups", 5000},
		{"app_storage_filesystem_avail_bytes", "backups", 5000},
	}
	for _, tt := range tests {
		if got := metricstest.Value(t, m.Registry(), tt.metric, "volume", tt.volume); got != tt.want {
			t.Errorf("%s{volume=%q} = %v, want %v", tt.metric, tt.volume, got, tt.want)
		}
	}
	if metricstest.Exists(t, m.Registry(), "app_storage_filesystem_size_bytes", "volume", "gone") {
		t.Error("unreadable volume was exported")
	}
	if !strings.Contains(logs.String(), "volume=gone") {
		t.Errorf("failure not logged: %q", logs.String())
	}
	if strings.Contains(logs.String(), "/srv") {
		t.Errorf("path leaked in log: %q", logs.String())
	}
	metricstest.Lint(t, m.Registry())
}

func TestFilesystemsBoundedVolumes(t *testing.T) {
	t.Parallel()
	m := newMetrics(t, metrics.WithNameLimit(1), metrics.WithStatfs(func(string) (metrics.FilesystemStats, error) {
		return metrics.FilesystemStats{Size: 1, Avail: 1}, nil
	}))
	if err := m.RegisterFilesystems(map[string]string{"a": "/a", "b": "/b", "c": "/c"}); err != nil {
		t.Fatal(err)
	}
	if !metricstest.Exists(t, m.Registry(), "app_storage_filesystem_size_bytes", "volume", "a") ||
		!metricstest.Exists(t, m.Registry(), "app_storage_filesystem_size_bytes", "volume", metrics.Other) {
		t.Error("expected volumes a and other")
	}
}

func TestDefaultStatfs(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	if err := m.RegisterFilesystems(map[string]string{"tmp": t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	// Only linux reads real values; elsewhere the series is left out.
	// Either way the scrape succeeds.
	metricstest.Lint(t, m.Registry())
}

func TestWithMetricName(t *testing.T) {
	t.Parallel()
	m := newMetrics(t,
		metrics.WithMetricName("health_status", "readiness_state"),
		metrics.WithMetricName("ready", "up"),
		metrics.WithMetricName("store_db_bytes", "db_size_bytes"),
		metrics.WithMetricName("storage_filesystem_size_bytes", "fs_size"),
		metrics.WithMetricName("store_tx_total", "tx_total"),
	)
	m.SetReady(true)
	m.StoreTx("a.b", time.Millisecond, metrics.TxOK)
	if err := m.RegisterHealth(func() metrics.HealthReport { return metrics.HealthReport{Status: "ready"} }); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterStoreSizes(func() (int64, int64) { return 7, 8 }); err != nil {
		t.Fatal(err)
	}
	statfs := metrics.WithStatfs(func(string) (metrics.FilesystemStats, error) { return metrics.FilesystemStats{Size: 9}, nil })
	m2 := newMetrics(t, statfs, metrics.WithMetricName("storage_filesystem_size_bytes", "fs_size"))
	if err := m2.RegisterFilesystems(map[string]string{"v": "/"}); err != nil {
		t.Fatal(err)
	}

	checks := []struct {
		reg    prometheus.Gatherer
		name   string
		labels []string
		want   float64
	}{
		{m.Registry(), "app_readiness_state", []string{"status", "ready"}, 1},
		{m.Registry(), "app_up", nil, 1},
		{m.Registry(), "app_db_size_bytes", nil, 7},
		{m.Registry(), "app_store_wal_bytes", nil, 8},
		{m.Registry(), "app_tx_total", []string{"name", "a.b", "result", "ok"}, 1},
		{m2.Registry(), "app_fs_size", []string{"volume", "v"}, 9},
	}
	for _, c := range checks {
		if got := metricstest.Value(t, c.reg, c.name, c.labels...); got != c.want {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
	}
	for _, old := range []string{"app_health_status", "app_ready", "app_store_db_bytes", "app_store_tx_total"} {
		if metricstest.Exists(t, m.Registry(), old) {
			t.Errorf("default name %s still exported", old)
		}
	}
}

func TestWithMetricNameInvalid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []metrics.Option
	}{
		{"unknown family", []metrics.Option{metrics.WithMetricName("nope", "x")}},
		{"invalid name", []metrics.Option{metrics.WithMetricName("ready", "bad name")}},
		{"empty name", []metrics.Option{metrics.WithMetricName("ready", "")}},
		{"duplicate of renamed", []metrics.Option{metrics.WithMetricName("ready", "x"), metrics.WithMetricName("build_info", "x")}},
		{"duplicate of default", []metrics.Option{metrics.WithMetricName("ready", "build_info")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := metrics.New("app", tt.opts...); !errors.Is(err, metrics.ErrInvalidOption) {
				t.Errorf("New = %v, want ErrInvalidOption", err)
			}
		})
	}
	// Swapping two names is valid.
	if _, err := metrics.New("app", metrics.WithMetricName("ready", "build_info"), metrics.WithMetricName("build_info", "ready")); err != nil {
		t.Errorf("swap: %v", err)
	}
}
