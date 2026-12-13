package httpmw_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// newRequest builds a server-side request with the test's context.
func newRequest(tb testing.TB, method, target string, body io.Reader) *http.Request {
	tb.Helper()
	ctx := context.Background()
	if t, ok := tb.(interface{ Context() context.Context }); ok {
		ctx = t.Context()
	}
	return httptest.NewRequestWithContext(ctx, method, target, body)
}

// ok is a handler that writes "ok".
func ok() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
}
