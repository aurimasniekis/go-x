package spa_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/spa"
)

// FuzzServeHTTP checks that no request path reaches a dot file or an API path,
// and that every answer is one of the documented statuses.
func FuzzServeHTTP(f *testing.F) {
	for _, s := range []string{"/", "/.env", "/a/../.env", "/assets/x", "/api/x", "//api", "/%2e/x", "/a.b/c", "/\\.env"} {
		f.Add(s)
	}
	h, err := spa.New(testTree(), spa.WithAPIPrefix("api"), spa.WithNonce(nil, "n"), spa.WithETag())
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, p string) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.URL.Path = p
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		switch rec.Code {
		case 200, 404:
		default:
			t.Fatalf("%q: status %d", p, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "not-real") || strings.Contains(body, "hidden") || strings.Contains(body, "security@") {
			t.Fatalf("%q: served a dot file: %q", p, body)
		}
	})
}
