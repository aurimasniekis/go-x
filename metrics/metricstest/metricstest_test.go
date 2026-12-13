package metricstest_test

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/aurimasniekis/go-x/metrics/metricstest"
)

// recorder is a testing.TB that records failures instead of failing.
type recorder struct {
	testing.TB
	mu     sync.Mutex
	errors []string
	fatal  bool
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	r.mu.Lock()
	r.fatal = true
	r.mu.Unlock()
	runtime.Goexit()
}

// run calls fn with a recorder in its own goroutine, so Fatalf can stop it.
func run(t *testing.T, fn func(tb testing.TB)) *recorder {
	t.Helper()
	r := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(r)
	}()
	<-done
	return r
}

func registry(t *testing.T) *prometheus.Registry {
	t.Helper()
	reg := prometheus.NewRegistry()
	jobs := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "jobs_total", Help: "Jobs run."}, []string{"job", "result"})
	queue := prometheus.NewGauge(prometheus.GaugeOpts{Name: "queue_depth", Help: "Queued items."})
	latency := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "latency_seconds", Help: "Latency.", Buckets: []float64{1}}, []string{"op"})
	summary := prometheus.NewSummary(prometheus.SummaryOpts{Name: "size_bytes", Help: "Sizes."})
	untyped := prometheus.NewUntypedFunc(prometheus.UntypedOpts{Name: "legacy_value", Help: "Untyped."}, func() float64 { return 7 })
	reg.MustRegister(jobs, queue, latency, summary, untyped)
	jobs.WithLabelValues("a", "ok").Add(2)
	jobs.WithLabelValues("a", "error").Inc()
	jobs.WithLabelValues("b", "ok").Inc()
	queue.Set(0)
	latency.WithLabelValues("read").Observe(0.25)
	latency.WithLabelValues("read").Observe(0.5)
	latency.WithLabelValues("write").Observe(2)
	summary.Observe(10)
	summary.Observe(30)
	return reg
}

func TestValueAndSum(t *testing.T) {
	t.Parallel()
	reg := registry(t)
	tests := []struct {
		name   string
		family string
		labels []string
		value  float64
		sum    float64
		exists bool
	}{
		{"counter total", "jobs_total", nil, 4, 0, true},
		{"counter by job", "jobs_total", []string{"job", "a"}, 3, 0, true},
		{"counter two labels", "jobs_total", []string{"job", "a", "result", "ok"}, 2, 0, true},
		{"no match", "jobs_total", []string{"job", "c"}, 0, 0, false},
		{"gauge zero", "queue_depth", nil, 0, 0, true},
		{"histogram", "latency_seconds", nil, 3, 2.75, true},
		{"histogram filtered", "latency_seconds", []string{"op", "read"}, 2, 0.75, true},
		{"summary", "size_bytes", nil, 2, 40, true},
		{"untyped", "legacy_value", nil, 7, 0, true},
		{"missing family", "nope_total", nil, 0, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if v := metricstest.Value(t, reg, tt.family, tt.labels...); v != tt.value {
				t.Errorf("Value = %v, want %v", v, tt.value)
			}
			if v := metricstest.Sum(t, reg, tt.family, tt.labels...); v != tt.sum {
				t.Errorf("Sum = %v, want %v", v, tt.sum)
			}
			if v := metricstest.Exists(t, reg, tt.family, tt.labels...); v != tt.exists {
				t.Errorf("Exists = %v, want %v", v, tt.exists)
			}
		})
	}
}

func TestOddLabels(t *testing.T) {
	t.Parallel()
	r := run(t, func(tb testing.TB) {
		tb.Helper()
		metricstest.Value(tb, registry(t), "jobs_total", "job")
	})
	if !r.fatal || !strings.Contains(r.errors[0], "odd number") {
		t.Errorf("errors = %q, fatal = %v", r.errors, r.fatal)
	}
}

// failing is a gatherer that always fails.
type failing struct{}

func (failing) Gather() ([]*dto.MetricFamily, error) { return nil, errors.New("collector failed") }

func TestGatherError(t *testing.T) {
	t.Parallel()
	for name, fn := range map[string]func(testing.TB){
		"Value": func(tb testing.TB) {
			tb.Helper()
			metricstest.Value(tb, failing{}, "x")
		},
		"Lint": func(tb testing.TB) {
			tb.Helper()
			metricstest.Lint(tb, failing{})
		},
	} {
		r := run(t, fn)
		if !r.fatal || len(r.errors) != 1 {
			t.Errorf("%s: errors = %q, fatal = %v", name, r.errors, r.fatal)
		}
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	reg := registry(t)
	good := `
# HELP queue_depth Queued items.
# TYPE queue_depth gauge
queue_depth 0
`
	metricstest.Compare(t, reg, good, "queue_depth")

	r := run(t, func(tb testing.TB) {
		tb.Helper()
		metricstest.Compare(tb, reg, strings.Replace(good, "queue_depth 0", "queue_depth 5", 1), "queue_depth")
	})
	if r.fatal || len(r.errors) != 1 || !strings.Contains(r.errors[0], "queue_depth") {
		t.Errorf("errors = %q, fatal = %v", r.errors, r.fatal)
	}
}

func TestLint(t *testing.T) {
	t.Parallel()
	metricstest.Lint(t, registry(t))

	bad := prometheus.NewRegistry()
	bad.MustRegister(prometheus.NewCounter(prometheus.CounterOpts{Name: "requests", Help: "Missing the _total suffix."}))
	r := run(t, func(tb testing.TB) {
		tb.Helper()
		metricstest.Lint(tb, bad)
	})
	if r.fatal || len(r.errors) == 0 || !strings.Contains(r.errors[0], "requests") {
		t.Errorf("errors = %q, fatal = %v", r.errors, r.fatal)
	}
}
