package spa_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aurimasniekis/go-x/spa"
)

func benchServe(b *testing.B, h http.Handler, target string) {
	b.Helper()
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, target, nil)
	b.ReportAllocs()
	for b.Loop() {
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
}

func BenchmarkAsset(b *testing.B) {
	benchServe(b, newHandler(b, testTree(), spa.WithETag()), "/assets/app-1a2b.js")
}

func BenchmarkShell(b *testing.B) {
	benchServe(b, newHandler(b, testTree()), "/projects/42")
}

func BenchmarkShellNonce(b *testing.B) {
	benchServe(b, newHandler(b, testTree(), spa.WithNonce(nil, "csp-nonce"), spa.WithCSP(spa.NonceCSP)), "/projects/42")
}
