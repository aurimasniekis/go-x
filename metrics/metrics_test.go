package metrics_test

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/aurimasniekis/go-x/metrics"
	"github.com/aurimasniekis/go-x/metrics/metricstest"
)

// newMetrics returns a Metrics without runtime collectors, failing the test
// on error.
func newMetrics(tb testing.TB, opts ...metrics.Option) *metrics.Metrics {
	tb.Helper()
	opts = append([]metrics.Option{metrics.WithoutRuntimeCollectors()}, opts...)
	m, err := metrics.New("app", opts...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	return m
}

// stepClock returns a clock that starts at a fixed instant and advances by
// step on every call.
func stepClock(step time.Duration) func() time.Time {
	var mu sync.Mutex
	t := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now := t
		t = t.Add(step)
		return now
	}
}

func TestNewErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		namespace string
		opts      []metrics.Option
		want      error
	}{
		{name: "empty namespace", namespace: "", want: metrics.ErrInvalidNamespace},
		{name: "leading digit", namespace: "1app", want: metrics.ErrInvalidNamespace},
		{name: "dash", namespace: "my-app", want: metrics.ErrInvalidNamespace},
		{name: "colon", namespace: "my:app", want: metrics.ErrInvalidNamespace},
		{name: "route limit", namespace: "app", opts: []metrics.Option{metrics.WithRouteLimit(0)}, want: metrics.ErrInvalidOption},
		{name: "name limit", namespace: "app", opts: []metrics.Option{metrics.WithNameLimit(-1)}, want: metrics.ErrInvalidOption},
		{
			name: "decreasing buckets", namespace: "app",
			opts: []metrics.Option{metrics.WithBuckets(metrics.Buckets{HTTP: []float64{1, 0.5}})},
			want: metrics.ErrInvalidOption,
		},
		{
			name: "duplicate buckets", namespace: "app",
			opts: []metrics.Option{metrics.WithBuckets(metrics.Buckets{Job: []float64{1, 1}})},
			want: metrics.ErrInvalidOption,
		},
		{
			name: "empty buckets", namespace: "app",
			opts: []metrics.Option{metrics.WithBuckets(metrics.Buckets{Backup: []float64{}})},
			want: metrics.ErrInvalidOption,
		},
		{name: "valid underscore", namespace: "_my_app2"},
		{name: "valid upper", namespace: "App"},
		{name: "nil option", namespace: "app", opts: []metrics.Option{nil}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, err := metrics.New(tt.namespace, tt.opts...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("New error = %v, want %v", err, tt.want)
			}
			if (m == nil) != (tt.want != nil) {
				t.Fatalf("New returned %v with error %v", m, err)
			}
			if m != nil && m.Namespace() != tt.namespace {
				t.Errorf("Namespace() = %q, want %q", m.Namespace(), tt.namespace)
			}
		})
	}
}

func TestBuildInfoAndReady(t *testing.T) {
	t.Parallel()
	m := newMetrics(t, metrics.WithBuildInfo(metrics.BuildInfo{Version: "v1.2.3", Revision: "abc123", GoVersion: "go1.27.0"}))
	metricstest.Compare(t, m.Registry(), `
# HELP app_build_info Build information of the running binary; always 1.
# TYPE app_build_info gauge
app_build_info{goversion="go1.27.0",revision="abc123",version="v1.2.3"} 1
# HELP app_ready 1 when the service is ready to serve traffic, 0 otherwise.
# TYPE app_ready gauge
app_ready 0
`, "app_build_info", "app_ready")

	m.SetReady(true)
	if v := metricstest.Value(t, m.Registry(), "app_ready"); v != 1 {
		t.Errorf("ready after SetReady(true) = %v, want 1", v)
	}
	m.SetReady(false)
	if v := metricstest.Value(t, m.Registry(), "app_ready"); v != 0 {
		t.Errorf("ready after SetReady(false) = %v, want 0", v)
	}
}

func TestRuntimeCollectors(t *testing.T) {
	t.Parallel()
	m, err := metrics.New("app")
	if err != nil {
		t.Fatal(err)
	}
	if !metricstest.Exists(t, m.Registry(), "go_goroutines") {
		t.Error("go_goroutines missing with the default collectors")
	}
	bare := newMetrics(t)
	if metricstest.Exists(t, bare.Registry(), "go_goroutines") {
		t.Error("go_goroutines present with WithoutRuntimeCollectors")
	}
	metricstest.Lint(t, m.Registry())
}

func TestRegister(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	c := prometheus.NewCounter(prometheus.CounterOpts{Namespace: m.Namespace(), Name: "orders_total", Help: "Orders placed."})
	if err := m.Register(c); err != nil {
		t.Fatalf("Register: %v", err)
	}
	c.Add(3)
	if v := metricstest.Value(t, m.Registry(), "app_orders_total"); v != 3 {
		t.Errorf("app_orders_total = %v, want 3", v)
	}
	again := prometheus.NewCounter(prometheus.CounterOpts{Namespace: m.Namespace(), Name: "orders_total", Help: "Orders placed."})
	other := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: m.Namespace(), Name: "queue_depth", Help: "Queued orders."})
	err := m.Register(again, other)
	if _, ok := errors.AsType[prometheus.AlreadyRegisteredError](err); !ok {
		t.Fatalf("Register duplicate error = %v, want AlreadyRegisteredError", err)
	}
	if !metricstest.Exists(t, m.Registry(), "app_queue_depth") {
		t.Error("collector after the failing one was not registered")
	}
}

func TestHandler(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	m.SetReady(true)
	_ = m.Handler()
	srv := httptest.NewServer(m.Handler()) // a second call reuses the first handler
	t.Cleanup(srv.Close)
	for range 2 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if !strings.Contains(string(body), "app_ready 1") {
			t.Errorf("body does not contain app_ready 1:\n%s", body)
		}
	}
	if v := metricstest.Value(t, m.Registry(), "promhttp_metric_handler_requests_total", "code", "200"); v < 1 {
		t.Errorf("promhttp_metric_handler_requests_total = %v, want >= 1", v)
	}
}

// failingCollector fails every collection.
type failingCollector struct{ desc *prometheus.Desc }

func (f failingCollector) Describe(ch chan<- *prometheus.Desc) { ch <- f.desc }

func (f failingCollector) Collect(ch chan<- prometheus.Metric) {
	ch <- prometheus.NewInvalidMetric(f.desc, errors.New("source unavailable"))
}

func TestHandlerLogsAndContinues(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	var mu sync.Mutex
	logger := slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, nil))
	m := newMetrics(t, metrics.WithLogger(logger), metrics.WithScrapeLimits(-1, -1))
	if err := m.Register(failingCollector{prometheus.NewDesc("app_broken", "Always fails.", nil, nil)}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "app_ready 0") {
		t.Errorf("other metrics missing:\n%s", rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(buf.String(), "source unavailable") {
		t.Errorf("scrape error not logged: %q", buf.String())
	}
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestNilMetrics(t *testing.T) {
	t.Parallel()
	var m *metrics.Metrics
	m.SetReady(true)
	m.StoreTx("users.create", time.Second, metrics.TxOK)
	m.TxObserver(nil)("users.create", time.Second, nil)
	m.JobRun("cleanup", time.Second, nil)
	m.BackupRun(time.Second, nil)
	if err := m.RegisterHealth(func() metrics.HealthReport { return metrics.HealthReport{} }); err != nil {
		t.Errorf("RegisterHealth = %v", err)
	}
	if err := m.Register(prometheus.NewCounter(prometheus.CounterOpts{Name: "x", Help: "x"})); err != nil {
		t.Errorf("Register = %v", err)
	}
	if m.Registry() != nil {
		t.Error("Registry() != nil")
	}
	if m.Namespace() != "" {
		t.Error("Namespace() != \"\"")
	}
	next := http.NotFoundHandler()
	if h := m.HTTPMiddleware(next); h == nil {
		t.Error("HTTPMiddleware returned nil")
	}
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("Handler status = %d, want 404", rec.Code)
	}
}
