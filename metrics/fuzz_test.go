package metrics_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/metrics"
	"github.com/aurimasniekis/go-x/metrics/metricstest"
)

// FuzzRouteLabel checks that whatever a route function returns, the route
// label is "unmatched", "other" or the returned value itself, and only
// when that value is a safe label.
func FuzzRouteLabel(f *testing.F) {
	for _, s := range []string{"", "/", "/users/{id}", "/\x00", "/\xff", strings.Repeat("/x", 80), "other", "unmatched"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, route string) {
		m := newMetrics(t, metrics.WithRoute(func(*http.Request) string { return route }))
		h := m.HTTPMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
		var label string
		switch {
		case route == "":
			label = metrics.Unmatched
		case safeLabel(route):
			label = route
		default:
			label = metrics.Other
		}
		if v := metricstest.Value(t, m.Registry(), "app_http_requests_total", "route", label); v != 1 {
			t.Fatalf("route %q: requests{route=%q} = %v, want 1", route, label, v)
		}
	})
}

// FuzzServeMuxPattern checks that every pattern http.ServeMux accepts
// yields a route label that is the path part of the pattern (a suffix
// starting with '/'), or "other" when that path is not a safe label.
func FuzzServeMuxPattern(f *testing.F) {
	for _, s := range []string{"/", "GET /a/{id}", "POST example.com/b/{rest...}", "/c/{$}", "GET  example.com/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, pattern string) {
		if !validPattern(pattern) {
			return
		}
		route := routeOf(t, pattern)
		if route == metrics.Other {
			return
		}
		if !strings.HasPrefix(route, "/") || !strings.HasSuffix(pattern, route) || !safeLabel(route) {
			t.Fatalf("pattern %q gave route %q", pattern, route)
		}
	})
}

// validPattern reports whether http.ServeMux accepts pattern.
func validPattern(pattern string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	http.NewServeMux().HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
	return true
}

// routeOf returns the route label the default route function gives a
// request whose Pattern is pattern.
func routeOf(tb testing.TB, pattern string) string {
	tb.Helper()
	m := newMetrics(tb)
	h := m.HTTPMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { r.Pattern = pattern }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(tb.Context(), http.MethodGet, "/", nil))
	fams, err := m.Registry().Gather()
	if err != nil {
		tb.Fatal(err)
	}
	for _, f := range fams {
		if f.GetName() != "app_http_requests_total" {
			continue
		}
		for _, l := range f.GetMetric()[0].GetLabel() {
			if l.GetName() == "route" {
				return l.GetValue()
			}
		}
	}
	tb.Fatal("no request recorded")
	return ""
}

func safeLabel(s string) bool {
	if len(s) > metrics.MaxValueLen || !utf8.ValidString(s) {
		return false
	}
	return !strings.ContainsFunc(s, unicode.IsControl)
}
