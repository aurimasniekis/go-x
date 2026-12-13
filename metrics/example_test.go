package metrics_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/aurimasniekis/go-x/metrics"
)

// scrape returns the lines of the exposition served by h that start with
// prefix.
func scrape(h http.Handler, prefix string) string {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	var out []string
	for line := range strings.Lines(rec.Body.String()) {
		if strings.HasPrefix(line, prefix) {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return strings.Join(out, "\n")
}

// A service creates one Metrics in main, wraps its mux with the HTTP
// middleware and serves the registry on a separate /metrics handler.
func Example() {
	m, err := metrics.New("shop", metrics.WithBuildInfo(metrics.BuildInfo{
		Version: "v1.4.0", Revision: "4f2a9c1", GoVersion: "go1.27.0", // from main's -X flags
	}))
	if err != nil {
		fmt.Println(err)
		return
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("order"))
	})
	app := m.HTTPMiddleware(mux) // wrap the mux itself so the route is known
	m.SetReady(true)

	for _, path := range []string{"/orders/1", "/orders/2", "/nope"} {
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	}

	fmt.Println(scrape(m.Handler(), "shop_build_info"))
	fmt.Println(scrape(m.Handler(), "shop_ready"))
	fmt.Println(scrape(m.Handler(), "shop_http_requests_total"))
	// Output:
	// shop_build_info{goversion="go1.27.0",revision="4f2a9c1",version="v1.4.0"} 1
	// shop_ready 1
	// shop_http_requests_total{code="2xx",method="GET",route="/orders/{id}"} 2
	// shop_http_requests_total{code="4xx",method="GET",route="unmatched"} 1
}

// Services register their own metrics on the same registry, named with the
// same namespace.
func ExampleMetrics_Register() {
	m, err := metrics.New("shop", metrics.WithoutRuntimeCollectors())
	if err != nil {
		fmt.Println(err)
		return
	}
	orders := prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: m.Namespace(),
		Name:      "orders_total",
		Help:      "Orders placed by payment kind.",
	}, []string{"payment"})
	if err := m.Register(orders); err != nil {
		fmt.Println(err)
		return
	}

	// Normalize label values from a closed list so a stray value cannot
	// create a new series.
	payments := metrics.NewEnum("card", "invoice")
	orders.WithLabelValues(payments.Value("card")).Inc()
	orders.WithLabelValues(payments.Value("bitcoin")).Inc()

	fmt.Println(scrape(m.Handler(), "shop_orders_total"))
	// Output:
	// shop_orders_total{payment="card"} 1
	// shop_orders_total{payment="other"} 1
}

// StoreTx and TxObserver record store transactions by name and result.
func ExampleMetrics_TxObserver() {
	m, err := metrics.New("shop", metrics.WithoutRuntimeCollectors())
	if err != nil {
		fmt.Println(err)
		return
	}
	errDuplicate := errors.New("duplicate key")
	observe := m.TxObserver(func(err error) metrics.TxResult {
		if errors.Is(err, errDuplicate) {
			return metrics.TxConstraint
		}
		return metrics.TxError
	})

	observe("orders.place", 3*time.Millisecond, nil)
	observe("orders.place", 2*time.Millisecond, fmt.Errorf("insert order: %w", errDuplicate))
	observe("orders.place", time.Second, context.DeadlineExceeded)

	fmt.Println(scrape(m.Handler(), "shop_store_tx_total"))
	// Output:
	// shop_store_tx_total{name="orders.place",result="constraint"} 1
	// shop_store_tx_total{name="orders.place",result="ok"} 1
	// shop_store_tx_total{name="orders.place",result="timeout"} 1
}

// JobRun records background jobs; alert on the last success timestamp to
// catch a job that stopped running.
func ExampleMetrics_JobRun() {
	m, err := metrics.New("shop",
		metrics.WithoutRuntimeCollectors(),
		metrics.WithNow(func() time.Time { return time.Unix(1_767_225_600, 0) }), // fixed clock for the example
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	m.JobRun("sessions.cleanup", 40*time.Millisecond, nil)
	m.JobRun("sessions.cleanup", time.Second, errors.New("database is locked"))

	fmt.Println(scrape(m.Handler(), "shop_job_runs_total"))
	fmt.Println(scrape(m.Handler(), "shop_job_last_success"))
	// Output:
	// shop_job_runs_total{job="sessions.cleanup",result="error"} 1
	// shop_job_runs_total{job="sessions.cleanup",result="ok"} 1
	// shop_job_last_success_timestamp_seconds{job="sessions.cleanup"} 1.7672256e+09
}

// RegisterHealth exports the cached state of a health checker at every
// scrape. The snapshot function adapts the checker's own report type.
func ExampleMetrics_RegisterHealth() {
	m, err := metrics.New("shop", metrics.WithoutRuntimeCollectors())
	if err != nil {
		fmt.Println(err)
		return
	}
	err = m.RegisterHealth(func() metrics.HealthReport {
		// In a service: convert checker.Snapshot() here.
		return metrics.HealthReport{Status: "ready", Checks: []metrics.HealthCheck{{Name: "db", Status: "ok"}}}
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(scrape(m.Handler(), "shop_health_status{status=\"ready\"}"))
	fmt.Println(scrape(m.Handler(), "shop_health_check_status{check=\"db\",status=\"ok\"}"))
	// Output:
	// shop_health_status{status="ready"} 1
	// shop_health_check_status{check="db",status="ok"} 1
}

// WithRoute takes the route label from a router other than http.ServeMux.
// The function runs after the handler, so it can read what the router
// stored.
func ExampleWithRoute() {
	type routeKey struct{}
	m, err := metrics.New("shop",
		metrics.WithoutRuntimeCollectors(),
		metrics.WithRoute(func(r *http.Request) string {
			holder, _ := r.Context().Value(routeKey{}).(*string)
			if holder == nil {
				return ""
			}
			return *holder
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	router := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if holder, _ := r.Context().Value(routeKey{}).(*string); holder != nil {
			*holder = "/carts/:id" // the template the router matched
		}
	})
	withHolder := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), routeKey{}, new(string))))
		})
	}
	app := withHolder(m.HTTPMiddleware(router))
	app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/carts/9", nil))

	fmt.Println(scrape(m.Handler(), "shop_http_requests_total"))
	// Output:
	// shop_http_requests_total{code="2xx",method="POST",route="/carts/:id"} 1
}
