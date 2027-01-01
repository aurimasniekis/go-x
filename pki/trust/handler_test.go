package trust_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aurimasniekis/go-x/pki/trust"
)

func TestHandler(t *testing.T) {
	t.Parallel()
	b := newBundle(t, newCA(t, "a", far).cert)
	etag := `"` + b.Digest() + `"`
	serve := func(b trust.Bundle, err error) http.Handler {
		return trust.Handler(func(context.Context) (trust.Bundle, error) { return b, err })
	}
	tests := []struct {
		name    string
		handler http.Handler
		method  string
		match   string
		status  int
		body    string
	}{
		{name: "get", handler: serve(b, nil), method: "GET", status: 200, body: string(b.PEM())},
		{name: "head", handler: serve(b, nil), method: "HEAD", status: 200},
		{name: "unchanged", handler: serve(b, nil), method: "GET", match: etag, status: 304},
		{name: "changed", handler: serve(b, nil), method: "GET", match: `"old"`, status: 200, body: string(b.PEM())},
		{name: "post", handler: serve(b, nil), method: "POST", status: 405, body: "Method Not Allowed\n"},
		{name: "error", handler: serve(b, errors.New("database password")), method: "GET", status: 503, body: "Service Unavailable\n"},
		{name: "empty", handler: serve(trust.Bundle{}, nil), method: "GET", status: 503, body: "Service Unavailable\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), tc.method, "/", nil)
			if tc.match != "" {
				req.Header.Set("If-None-Match", tc.match)
			}
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, req)
			res := rec.Result()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != tc.status || string(body) != tc.body {
				t.Fatalf("%d %q", res.StatusCode, body)
			}
			if tc.status == 405 && res.Header.Get("Allow") != "GET, HEAD" {
				t.Fatalf("Allow = %q", res.Header.Get("Allow"))
			}
			if tc.status == 200 && res.Header.Get("Cache-Control") != "no-cache" {
				t.Fatalf("Cache-Control = %q", res.Header.Get("Cache-Control"))
			}
			if tc.status == 200 && (res.Header.Get("ETag") != etag || res.Header.Get("Content-Type") != "application/x-pem-file") {
				t.Fatalf("headers %v", res.Header)
			}
		})
	}
}
