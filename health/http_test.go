package health_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/health"
)

func serve(t *testing.T, h http.Handler, method string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, "/", nil))
	return rec
}

func TestReadinessStatusCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		opts     []health.Option
		lifecyle func(*health.Checker)
		check    health.Check
		wantCode int
		want     health.Status
	}{
		{"starting", nil, func(*health.Checker) {}, health.Check{Func: ok}, 503, health.StatusStarting},
		{"ready", nil, (*health.Checker).MarkReady, health.Check{Required: true, Func: ok}, 200, health.StatusReady},
		{"degraded", nil, (*health.Checker).MarkReady, health.Check{Func: failing(errDown)}, 200, health.StatusDegraded},
		{"degraded 503", []health.Option{health.WithDegradedStatus(503)}, (*health.Checker).MarkReady, health.Check{Func: failing(errDown)}, 503, health.StatusDegraded},
		{"failed", nil, (*health.Checker).MarkReady, health.Check{Required: true, Func: failing(errDown)}, 503, health.StatusFailed},
		{"stopping", nil, func(c *health.Checker) { c.MarkReady(); c.MarkStopping() }, health.Check{Func: ok}, 503, health.StatusStopping},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := health.New(tt.opts...)
			tt.check.Name = "dep"
			c.MustAdd(tt.check)
			tt.lifecyle(c)
			for _, h := range []http.Handler{c.Readiness(), c.Details()} {
				rec := serve(t, h, http.MethodGet)
				var rep health.Report
				if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
					t.Fatalf("body %q: %v", rec.Body, err)
				}
				if rec.Code != tt.wantCode || rep.Status != tt.want {
					t.Errorf("got %d %q, want %d %q", rec.Code, rep.Status, tt.wantCode, tt.want)
				}
			}
			if rec := serve(t, c.Liveness(), http.MethodGet); rec.Code != 200 || rec.Body.String() != "{\"status\":\"ok\"}\n" {
				t.Errorf("liveness = %d %q", rec.Code, rec.Body)
			}
		})
	}
}

func TestReadinessHidesDetails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		opts    []health.Option
		handler func(*health.Checker) http.Handler
		want    bool
	}{
		{"readiness", nil, (*health.Checker).Readiness, false},
		{"readiness with details", []health.Option{health.WithDetails()}, (*health.Checker).Readiness, true},
		{"details", nil, (*health.Checker).Details, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := health.New(append(tt.opts, health.WithClock(newFakeClock()))...)
			c.MustAdd(health.Check{Name: "data", Required: true, Func: failing(health.Fail("not_writable", errDown))})
			c.MarkReady()
			body := serve(t, tt.handler(c), http.MethodGet).Body.String()
			if got := strings.Contains(body, "connection refused"); got != tt.want {
				t.Errorf("detail shown = %v, want %v: %s", got, tt.want, body)
			}
			if !strings.Contains(body, "\"code\":\"not_writable\"") {
				t.Errorf("code missing: %s", body)
			}
		})
	}
	// Hiding details must not change the cached report.
	c := health.New()
	c.MustAdd(health.Check{Name: "a", Func: failing(errDown)})
	c.MarkReady()
	serve(t, c.Readiness(), http.MethodGet)
	if d := c.Snapshot().Checks[0].Detail; d != "connection refused" {
		t.Errorf("cached detail = %q", d)
	}
}

func TestReadinessBody(t *testing.T) {
	t.Parallel()
	c := health.New(health.WithClock(newFakeClock()))
	c.MustAdd(
		health.Check{Name: "db", Required: true, Func: ok},
		health.Check{Name: "cache", Func: failing(errDown)},
	)
	c.MarkReady()
	rec := serve(t, c.Readiness(), http.MethodGet)
	want := `{"status":"degraded","checks":[{"name":"db","status":"ok","required":true},` +
		`{"name":"cache","status":"degraded","required":false,"code":"check_failed"}],"checked_at":"2026-01-02T03:04:05Z"}` + "\n"
	if got := rec.Body.String(); got != want {
		t.Errorf("body:\n%s\nwant:\n%s", got, want)
	}
	h := rec.Header()
	if h.Get("Content-Type") != "application/json" || h.Get("Cache-Control") != "no-store" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers = %v", h)
	}
}

func TestHandlerMethods(t *testing.T) {
	t.Parallel()
	c := health.New()
	c.MarkReady()
	for name, h := range map[string]http.Handler{"liveness": c.Liveness(), "readiness": c.Readiness(), "details": c.Details()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			head := serve(t, h, http.MethodHead)
			if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Type") != "application/json" {
				t.Errorf("HEAD = %d %q %v", head.Code, head.Body, head.Header())
			}
			post := serve(t, h, http.MethodPost)
			if post.Code != http.StatusMethodNotAllowed || post.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("POST = %d %v", post.Code, post.Header())
			}
		})
	}
}
