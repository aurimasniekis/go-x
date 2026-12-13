package metrics_test

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/metrics"
	"github.com/aurimasniekis/go-x/metrics/metricstest"
)

// serve sends one request through h and returns the recorder.
func serve(tb testing.TB, h http.Handler, method, target string) *httptest.ResponseRecorder {
	tb.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(tb.Context(), method, target, nil))
	return rec
}

func TestHTTPMiddlewareLabels(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("POST example.com/items", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	mux.HandleFunc("/silent", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/fail", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusServiceUnavailable)
	})
	mux.HandleFunc("/early", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusAccepted)
	})
	m := newMetrics(t)
	h := m.HTTPMiddleware(mux)

	tests := []struct {
		name, method, target          string
		route, methodLabel, codeClass string
	}{
		{"pattern route", http.MethodGet, "/users/42", "/users/{id}", "GET", "2xx"},
		{"same route other id", http.MethodGet, "/users/7", "/users/{id}", "GET", "2xx"},
		{"host pattern", http.MethodPost, "http://example.com/items", "/items", "POST", "2xx"},
		{"nothing written", http.MethodPut, "/silent", "/silent", "PUT", "2xx"},
		{"error status", http.MethodGet, "/fail", "/fail", "GET", "5xx"},
		{"informational first", http.MethodGet, "/early", "/early", "GET", "2xx"},
		{"unmatched", http.MethodGet, "/missing/path", metrics.Unmatched, "GET", "4xx"},
		{"method mismatch", http.MethodDelete, "/users/42", metrics.Unmatched, "DELETE", "4xx"},
		{"unknown method", "PURGE", "/silent", "/silent", metrics.Other, "2xx"},
	}
	for _, tt := range tests {
		before := metricstest.Value(t, m.Registry(), "app_http_requests_total",
			"route", tt.route, "method", tt.methodLabel, "code", tt.codeClass)
		serve(t, h, tt.method, tt.target)
		after := metricstest.Value(t, m.Registry(), "app_http_requests_total",
			"route", tt.route, "method", tt.methodLabel, "code", tt.codeClass)
		if after != before+1 {
			t.Errorf("%s: requests{route=%q,method=%q,code=%q} went %v -> %v",
				tt.name, tt.route, tt.methodLabel, tt.codeClass, before, after)
		}
	}
	if v := metricstest.Value(t, m.Registry(), "app_http_request_duration_seconds"); v != float64(len(tests)) {
		t.Errorf("duration observations = %v, want %d", v, len(tests))
	}
	if v := metricstest.Value(t, m.Registry(), "app_http_requests_in_flight"); v != 0 {
		t.Errorf("in flight after requests = %v, want 0", v)
	}
}

func TestHTTPMiddlewareExposition(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(http.ResponseWriter, *http.Request) {})
	m := newMetrics(t,
		metrics.WithNow(stepClock(30*time.Millisecond)),
		metrics.WithBuckets(metrics.Buckets{HTTP: []float64{0.01, 0.1, 1}}))
	h := m.HTTPMiddleware(mux)
	serve(t, h, http.MethodGet, "/items/1")
	serve(t, h, http.MethodGet, "/items/2")
	metricstest.Compare(t, m.Registry(), `
# HELP app_http_request_duration_seconds HTTP request duration by route template and method.
# TYPE app_http_request_duration_seconds histogram
app_http_request_duration_seconds_bucket{method="GET",route="/items/{id}",le="0.01"} 0
app_http_request_duration_seconds_bucket{method="GET",route="/items/{id}",le="0.1"} 2
app_http_request_duration_seconds_bucket{method="GET",route="/items/{id}",le="1"} 2
app_http_request_duration_seconds_bucket{method="GET",route="/items/{id}",le="+Inf"} 2
app_http_request_duration_seconds_sum{method="GET",route="/items/{id}"} 0.06
app_http_request_duration_seconds_count{method="GET",route="/items/{id}"} 2
# HELP app_http_requests_in_flight HTTP requests currently being served.
# TYPE app_http_requests_in_flight gauge
app_http_requests_in_flight 0
# HELP app_http_requests_total HTTP requests by route template, method and status class.
# TYPE app_http_requests_total counter
app_http_requests_total{code="2xx",method="GET",route="/items/{id}"} 2
`, "app_http_request_duration_seconds", "app_http_requests_in_flight", "app_http_requests_total")
}

func TestHTTPMiddlewareInFlight(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	var during float64
	h := m.HTTPMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		during = metricstest.Value(t, m.Registry(), "app_http_requests_in_flight")
	}))
	serve(t, h, http.MethodGet, "/")
	if during != 1 {
		t.Errorf("in flight during request = %v, want 1", during)
	}
	if v := metricstest.Value(t, m.Registry(), "app_http_requests_in_flight"); v != 0 {
		t.Errorf("in flight after request = %v, want 0", v)
	}
}

func TestHTTPMiddlewarePanic(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	h := m.HTTPMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	func() {
		defer func() {
			if p := recover(); p != http.ErrAbortHandler { //nolint:errorlint // recover returns the panic value itself
				t.Errorf("recovered %v, want ErrAbortHandler", p)
			}
		}()
		serve(t, h, http.MethodGet, "/")
	}()
	if v := metricstest.Value(t, m.Registry(), "app_http_requests_total", "code", "5xx", "route", metrics.Unmatched); v != 1 {
		t.Errorf("5xx after panic = %v, want 1", v)
	}
	if v := metricstest.Value(t, m.Registry(), "app_http_requests_in_flight"); v != 0 {
		t.Errorf("in flight after panic = %v, want 0", v)
	}
}

func TestHTTPMiddlewareRouteOptions(t *testing.T) {
	t.Parallel()
	m := newMetrics(t, metrics.WithRouteLimit(2), metrics.WithRoute(func(r *http.Request) string {
		return r.Header.Get("X-Route")
	}))
	h := m.HTTPMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, route := range []string{"/a", "/b", "/c", "/a", "", "/bad\x00"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Header.Set("X-Route", route)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	want := map[string]float64{"/a": 2, "/b": 1, metrics.Other: 2, metrics.Unmatched: 1}
	for route, n := range want {
		if v := metricstest.Value(t, m.Registry(), "app_http_requests_total", "route", route); v != n {
			t.Errorf("requests{route=%q} = %v, want %v", route, v, n)
		}
	}
	if metricstest.Exists(t, m.Registry(), "app_http_requests_total", "route", "/c") {
		t.Error("route beyond the limit was exported")
	}
}

// hijackRecorder is a ResponseRecorder that supports hijacking.
type hijackRecorder struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (h *hijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return h.conn, bufio.NewReadWriter(bufio.NewReader(h.conn), bufio.NewWriter(h.conn)), nil
}

func TestHTTPMiddlewareWriterFeatures(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/stream", func(w http.ResponseWriter, _ *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			t.Error("writer is not a Flusher")
			return
		}
		f.Flush()
		_, _ = fmt.Fprint(w, "data: x\n\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("ResponseController.Flush: %v", err)
		}
	})
	mux.HandleFunc("/upgrade", func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("writer is not a Hijacker")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("Hijack: %v", err)
			return
		}
		_ = conn.Close()
	})
	mux.HandleFunc("/nohijack", func(w http.ResponseWriter, _ *http.Request) {
		_, _, err := w.(http.Hijacker).Hijack() //nolint:errcheck,forcetypeassert // checked by the test above
		if !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("Hijack on a recorder = %v, want ErrNotSupported", err)
		}
	})
	h := m.HTTPMiddleware(mux)

	rec := serve(t, h, http.MethodGet, "/stream")
	if !rec.Flushed {
		t.Error("flush did not reach the recorder")
	}
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	hrec := &hijackRecorder{ResponseRecorder: httptest.NewRecorder(), conn: server}
	h.ServeHTTP(hrec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/upgrade", nil))
	serve(t, h, http.MethodGet, "/nohijack")

	for route, code := range map[string]string{"/stream": "2xx", "/upgrade": "1xx", "/nohijack": "2xx"} {
		if v := metricstest.Value(t, m.Registry(), "app_http_requests_total", "route", route, "code", code); v != 1 {
			t.Errorf("requests{route=%q,code=%q} = %v, want 1", route, code, v)
		}
	}
}

func TestHTTPMiddlewareRace(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /r/{n}", func(http.ResponseWriter, *http.Request) {})
	h := m.HTTPMiddleware(mux)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	const workers, each = 8, 25
	errs := make(chan error, workers)
	for w := range workers {
		go func() {
			for i := range each {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("%s/r/%d", srv.URL, w*each+i), nil)
				if err != nil {
					errs <- err
					return
				}
				resp, err := srv.Client().Do(req)
				if err != nil {
					errs <- err
					return
				}
				_ = resp.Body.Close()
			}
			errs <- nil
		}()
	}
	for range workers {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if v := metricstest.Value(t, m.Registry(), "app_http_requests_total", "route", "/r/{n}"); v != workers*each {
		t.Errorf("requests = %v, want %d", v, workers*each)
	}
}
