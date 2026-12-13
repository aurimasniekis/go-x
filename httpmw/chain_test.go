package httpmw_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

func tag(s string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, s)
			next.ServeHTTP(w, r)
		})
	}
}

func TestChain(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		mws  []func(http.Handler) http.Handler
		want string
	}{
		{name: "none", want: "ok"},
		{name: "one", mws: []func(http.Handler) http.Handler{tag("a")}, want: "aok"},
		{name: "order", mws: []func(http.Handler) http.Handler{tag("a"), tag("b"), tag("c")}, want: "abcok"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			chain := httpmw.Chain(tt.mws...)
			if len(tt.mws) > 0 {
				tt.mws[0] = tag("x") // Chain must not see later changes
			}
			w := httptest.NewRecorder()
			chain(ok()).ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
			if w.Body.String() != tt.want {
				t.Errorf("body = %q, want %q", w.Body, tt.want)
			}
		})
	}
}
