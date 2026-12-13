package metrics_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func BenchmarkHTTPMiddleware(b *testing.B) {
	m := newMetrics(b)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/{id}", func(http.ResponseWriter, *http.Request) {})
	h := m.HTTPMiddleware(mux)
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/users/42", nil)
	w := httptest.NewRecorder()
	b.ReportAllocs()
	for b.Loop() {
		h.ServeHTTP(w, req)
	}
}

func BenchmarkStoreTx(b *testing.B) {
	m := newMetrics(b)
	b.ReportAllocs()
	for b.Loop() {
		m.StoreTx("users.create", time.Millisecond, "ok")
	}
}
