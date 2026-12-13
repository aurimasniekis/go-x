package httpmw_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

// TestStackConcurrent runs the whole stack from many goroutines; with -race
// it checks that the middleware share no mutable state between requests.
func TestStackConcurrent(t *testing.T) {
	t.Parallel()
	rs := testResolver(t)
	var mu sync.Mutex
	count := 0
	h := httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{}),
		rs.Middleware,
		httpmw.SecurityHeaders(httpmw.SecurityConfig{HSTS: true}),
		httpmw.NoStore("/api/"),
		httpmw.AccessLog(httpmw.AccessLogConfig{Hook: func(*httpmw.Record) { mu.Lock(); count++; mu.Unlock() }}),
		httpmw.Recover(nil, nil),
		httpmw.LimitBody(1<<10, nil),
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("panic") {
			panic("boom")
		}
		_, _ = w.Write([]byte(httpmw.RequestIDFrom(r.Context())))
	}))
	const n = 64
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			target := "/api/x"
			if i%4 == 0 {
				target += "?panic=1"
			}
			r := newRequest(t, http.MethodGet, target, nil)
			r.RemoteAddr = "10.0.0.1:1"
			r.Header.Set("X-Forwarded-For", "203.0.113.7")
			h.ServeHTTP(httptest.NewRecorder(), r)
		})
	}
	wg.Wait()
	if count != n {
		t.Errorf("hook ran %d times, want %d", count, n)
	}
}
