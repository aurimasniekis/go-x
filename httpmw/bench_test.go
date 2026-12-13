package httpmw_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

func BenchmarkResolve(b *testing.B) {
	rs := testResolver(b)
	r := newRequest(b, http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:5000"
	r.Header.Add("X-Forwarded-For", "192.0.2.66, 203.0.113.7, 10.0.0.3")
	r.Header.Add("X-Forwarded-For", "10.0.0.2")
	for b.Loop() {
		_ = rs.Resolve(r)
	}
}

func BenchmarkStack(b *testing.B) {
	h := httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{}),
		httpmw.Resolver{}.Middleware,
		httpmw.SecurityHeaders(httpmw.SecurityConfig{}),
		httpmw.AccessLog(httpmw.AccessLogConfig{}),
		httpmw.Recover(nil, nil),
	)(ok())
	r := newRequest(b, http.MethodGet, "/", nil)
	for b.Loop() {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
}
