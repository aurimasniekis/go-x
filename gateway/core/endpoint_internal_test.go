package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func fuzzRoute(tb testing.TB) (*route, *url.URL) {
	tb.Helper()
	rt, err := compileEndpoint(Endpoint{Name: "api", Upstream: "https://api.example.com/base", Cookies: true})
	if err != nil {
		tb.Fatal(err)
	}
	return rt, &url.URL{Scheme: "https", Host: "api.example.com", Path: "/base/dir/item", RawQuery: "q=1"}
}

// A rewritten reference stays below the endpoint, or names in full a host that
// is none of the gateway's names that it knows: following it, a client never
// gets somewhere else on the gateway under one of them.
func FuzzEndpointLocation(f *testing.F) {
	for _, seed := range []string{
		"next", "../../x", "/base/x", "/base/%2e%2e/x", "//other/x", `/\elsewhere`, "http:/x", "https://api.example.com/base/..%2f..",
		"?a", "#b", "///x", "mailto:a@b", "https://gateway.invalid/b", "//GATEWAY.invalid.:443/b",
		"https://other.invalid:0443/b",
	} {
		f.Add(seed)
	}
	rt, sent := fuzzRoute(f)
	names := namesOf("gateway.invalid", []string{"other.invalid"})
	page, err := url.Parse("https://gateway.invalid/api/dir/item")
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, value string) {
		out, ok := rt.location(value, sent, names)
		if !ok {
			return
		}
		ref, err := url.Parse(out)
		if err != nil {
			t.Fatalf("%q became %q: %v", value, out, err)
		}
		if ref.IsAbs() {
			if (ref.Scheme == "http" || ref.Scheme == "https") && ref.Host == "" {
				t.Fatalf("%q became %q", value, out)
			}
			// What names the gateway would keep the client on its origin.
			if name := strings.ToLower(strings.TrimSuffix(ref.Hostname(), ".")); name == page.Host || name == "other.invalid" {
				t.Fatalf("%q became %q, which names the gateway", value, out)
			}
			return
		}
		to := page.ResolveReference(ref)
		path := to.EscapedPath()
		if !strings.HasPrefix(out, "/api") || to.Host != page.Host || path != "/api" && !strings.HasPrefix(path, "/api/") {
			t.Fatalf("%q became %q, which is %s", value, out, to)
		}
		if _, err := parseTarget(path); err != nil {
			t.Fatalf("%q became %q: %v", value, out, err)
		}
	})
}

func FuzzEndpointCookie(f *testing.F) {
	for _, seed := range []string{"a=1", "a=1; Path=/", "a=1; Path=/base/x", "a=1; Domain=example.com", "a=1; Path=/base/%2e%2e"} {
		f.Add(seed)
	}
	rt, sent := fuzzRoute(f)
	f.Fuzz(func(t *testing.T, value string) {
		out, ok := rt.cookie(value, sent)
		if !ok {
			return
		}
		c, err := http.ParseSetCookie(out)
		if err != nil {
			t.Fatalf("%q became %q: %v", value, out, err)
		}
		if c.Domain != "" || c.Path != "/api" && !strings.HasPrefix(c.Path, "/api/") {
			t.Fatalf("%q became %q", value, out)
		}
	})
}

// The table can change between the lookup of an endpoint and the registration
// of its flow, which no test can make happen from outside.
func TestAFlowOfAReplacedEndpointDoesNotStart(t *testing.T) {
	t.Parallel()
	decided := false
	g, err := New(WithDecider(DeciderFunc(func(context.Context, Operation, bool) (Verdict, error) {
		decided = true
		return Verdict{Allow: true}, nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	h, err := g.NewEndpointHandler(EndpointConfig{
		Endpoints: []Endpoint{{Name: "api", Upstream: "https://api.example.com", Plaintext: true}},
		Authenticator: AuthenticatorFunc(func(context.Context, *http.Request) (Identity, error) {
			return Identity{ID: "alice"}, nil
		}),
		IdentityHeaders: []string{"Authorization"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Replaced, and still what this request looked up.
	g.retire([]*route{h.routes["api"]})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/x", nil))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"cut"`) || decided {
		t.Errorf("%d %s, decided %v", w.Code, w.Body, decided)
	}
}

func BenchmarkEndpointLocation(b *testing.B) {
	rt, sent := fuzzRoute(b)
	for b.Loop() {
		rt.location("https://api.example.com/base/next?page=2", sent, gatewayNames{})
	}
}

func BenchmarkHeaderTransform(b *testing.B) {
	t := HeaderTransform{Set: map[string]string{"X-Rule": "v"}, Remove: []string{"X-Internal"}}
	h := http.Header{"Accept": {"*/*"}, "Content-Type": {"application/json"}, "X-Internal": {"x"}}
	for b.Loop() {
		t.allowed(nil)
		t.apply(h)
	}
}
