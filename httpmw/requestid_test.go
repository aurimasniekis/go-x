package httpmw_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
	"github.com/aurimasniekis/go-x/ulid"
)

func TestRequestID(t *testing.T) {
	t.Parallel()
	fixed := func() string { return "fixed-id" }
	tests := []struct {
		name     string
		cfg      httpmw.RequestIDConfig
		incoming string
		want     string // "" means: a new ULID
		header   string
	}{
		{name: "new ULID by default", want: ""},
		{name: "incoming ignored by default", incoming: "client-chosen", want: ""},
		{name: "custom generator", cfg: httpmw.RequestIDConfig{New: fixed}, incoming: "client-chosen", want: "fixed-id"},
		{name: "trusted incoming accepted", cfg: httpmw.RequestIDConfig{TrustIncoming: true, New: fixed}, incoming: "gw.Req_42-a", want: "gw.Req_42-a"},
		{name: "trusted incoming at max length", cfg: httpmw.RequestIDConfig{TrustIncoming: true, New: fixed}, incoming: strings.Repeat("a", 64), want: strings.Repeat("a", 64)},
		{name: "trusted incoming too long", cfg: httpmw.RequestIDConfig{TrustIncoming: true, New: fixed}, incoming: strings.Repeat("a", 65), want: "fixed-id"},
		{name: "trusted incoming with space", cfg: httpmw.RequestIDConfig{TrustIncoming: true, New: fixed}, incoming: "a b", want: "fixed-id"},
		{name: "trusted incoming with quote", cfg: httpmw.RequestIDConfig{TrustIncoming: true, New: fixed}, incoming: "a\"b", want: "fixed-id"},
		{name: "trusted incoming non-ASCII", cfg: httpmw.RequestIDConfig{TrustIncoming: true, New: fixed}, incoming: "ab\xc3\xa9", want: "fixed-id"},
		{name: "trusted but absent", cfg: httpmw.RequestIDConfig{TrustIncoming: true, New: fixed}, want: "fixed-id"},
		{name: "custom header", cfg: httpmw.RequestIDConfig{Header: "X-Trace", TrustIncoming: true, New: fixed}, incoming: "abc", want: "abc", header: "X-Trace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			header := tt.header
			if header == "" {
				header = httpmw.RequestIDHeader
			}
			var inCtx string
			h := httpmw.RequestID(tt.cfg)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				inCtx = httpmw.RequestIDFrom(r.Context())
			}))
			r := newRequest(t, http.MethodGet, "/", nil)
			if tt.incoming != "" {
				r.Header.Set(header, tt.incoming)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			got := w.Header().Get(header)
			if got != inCtx {
				t.Errorf("response header %q != context %q", got, inCtx)
			}
			if tt.want == "" {
				if _, err := ulid.Parse(got); err != nil {
					t.Errorf("id %q is not a ULID: %v", got, err)
				}
				return
			}
			if got != tt.want {
				t.Errorf("id = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRequestIDUnique(t *testing.T) {
	t.Parallel()
	h := httpmw.RequestID(httpmw.RequestIDConfig{})(ok())
	seen := map[string]bool{}
	for range 100 {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
		id := w.Header().Get(httpmw.RequestIDHeader)
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}

func TestRequestIDContext(t *testing.T) {
	t.Parallel()
	if got := httpmw.RequestIDFrom(t.Context()); got != "" {
		t.Errorf("RequestIDFrom(empty) = %q", got)
	}
	if got := httpmw.RequestIDFrom(httpmw.WithRequestID(t.Context(), "job-1")); got != "job-1" {
		t.Errorf("RequestIDFrom = %q, want job-1", got)
	}
}
