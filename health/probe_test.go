package health_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/health"
)

// roundTripper answers requests with a function instead of the network.
type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func respond(code int, body string) roundTripper {
	return func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: code,
			Status:     strconv.Itoa(code) + " " + http.StatusText(code),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	}
}

func TestProbe(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		url     string
		rt      roundTripper
		want    error
		wantMsg string
		body    bool
	}{
		{"200", "http://127.0.0.1:8080/readyz", respond(200, `{"status":"ready"}`), nil, "", false},
		{"204", "http://127.0.0.1:8080/readyz", respond(204, ""), nil, "", false},
		{
			"503 report", "http://127.0.0.1:8080/readyz", respond(503, `{"status":"stopping","checks":[]}`), health.ErrUnhealthy,
			"health: unhealthy: http://127.0.0.1:8080/readyz answered 503 Service Unavailable (status stopping)", true,
		},
		{
			"body not echoed by default", "http://127.0.0.1:8080/readyz", respond(503, "password=hunter2"), health.ErrUnhealthy,
			"health: unhealthy: http://127.0.0.1:8080/readyz answered 503 Service Unavailable", false,
		},
		{
			"json body not echoed by default", "http://127.0.0.1:8080/readyz", respond(503, `{"status":"hunter2"}`), health.ErrUnhealthy,
			"health: unhealthy: http://127.0.0.1:8080/readyz answered 503 Service Unavailable", false,
		},
		{
			"500 text", "https://svc.example.com/readyz", respond(500, "boom\n\x00\tlater"), health.ErrUnhealthy,
			"health: unhealthy: https://svc.example.com/readyz answered 500 Internal Server Error (boom later)", true,
		},
		{
			"302", "http://127.0.0.1/readyz", respond(302, ""), health.ErrUnhealthy,
			"health: unhealthy: http://127.0.0.1/readyz answered 302 Found", false,
		},
		{
			"password redacted", "http://user:secret@127.0.0.1/readyz", respond(503, ""), health.ErrUnhealthy,
			"health: unhealthy: http://user:xxxxx@127.0.0.1/readyz answered 503 Service Unavailable", false,
		},
		{
			"query and fragment redacted", "http://127.0.0.1/readyz?token=secret#frag", respond(503, ""), health.ErrUnhealthy,
			"health: unhealthy: http://127.0.0.1/readyz answered 503 Service Unavailable", false,
		},
		{"transport error", "http://127.0.0.1/readyz", func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		}, nil, "health: probe http://127.0.0.1/readyz: connection refused", false},
		{"no scheme", "127.0.0.1:8080/readyz", nil, health.ErrInvalidURL, "", false},
		{"ftp", "ftp://127.0.0.1/readyz", nil, health.ErrInvalidURL, "", false},
		{"no host", "http:///readyz", nil, health.ErrInvalidURL, "", false},
		{"unparsable", "http://[::1/readyz", nil, health.ErrInvalidURL, "", false},
		{"unparsable password", "http://u:secret@[::1/readyz", nil, health.ErrInvalidURL, "", false},
		{"unparsable query", "http://[::1/readyz?token=secret", nil, health.ErrInvalidURL, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := tt.rt
			if rt == nil {
				rt = func(*http.Request) (*http.Response, error) {
					t.Error("request sent for an invalid URL")
					return nil, errors.New("unexpected")
				}
			}
			p := health.Prober{Client: &http.Client{Transport: rt}, IncludeBody: tt.body}
			err := p.Probe(t.Context(), tt.url)
			if tt.want != nil && !errors.Is(err, tt.want) || tt.want == nil && tt.wantMsg == "" && err != nil {
				t.Fatalf("Probe = %v, want %v", err, tt.want)
			}
			if tt.wantMsg != "" && (err == nil || err.Error() != tt.wantMsg) {
				t.Errorf("message = %v\nwant      %s", err, tt.wantMsg)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Errorf("password leaked: %v", err)
			}
		})
	}
}

func TestProbeRequest(t *testing.T) {
	t.Parallel()
	var got *http.Request
	p := health.Prober{Client: &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		got = r
		return respond(200, "")(r)
	})}}
	if err := p.Probe(t.Context(), "http://127.0.0.1:9/readyz?full=1"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URL.String() != "http://127.0.0.1:9/readyz?full=1" || got.Header.Get("Accept") != "application/json" {
		t.Errorf("request = %s %s %v", got.Method, got.URL, got.Header)
	}
	if _, ok := got.Context().Deadline(); !ok {
		t.Error("default timeout not applied")
	}
}

func TestProbeTimeout(t *testing.T) {
	t.Parallel()
	blocked := roundTripper(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	err := health.Prober{Client: &http.Client{Transport: blocked}, Timeout: time.Millisecond}.Probe(t.Context(), "http://127.0.0.1/")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Probe = %v, want deadline exceeded", err)
	}

	var deadline bool
	noTimeout := roundTripper(func(r *http.Request) (*http.Response, error) {
		_, deadline = r.Context().Deadline()
		return respond(200, "")(r)
	})
	if err := (health.Prober{Client: &http.Client{Transport: noTimeout}, Timeout: -1}).Probe(t.Context(), "http://127.0.0.1/"); err != nil || deadline {
		t.Errorf("negative timeout: err %v, deadline %v", err, deadline)
	}
}

// The default client talks to a loopback server and does not follow
// redirects.
func TestProbeDefaultClient(t *testing.T) {
	t.Parallel()
	c := health.New()
	mux := http.NewServeMux()
	mux.Handle("/readyz", c.Readiness())
	mux.Handle("/moved", http.RedirectHandler("/livez", http.StatusFound))
	mux.Handle("/livez", c.Liveness())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if err := (health.Prober{IncludeBody: true}).Probe(t.Context(), srv.URL+"/readyz"); !errors.Is(err, health.ErrUnhealthy) || !strings.Contains(err.Error(), "(status starting)") {
		t.Errorf("starting: %v", err)
	}
	c.MarkReady()
	if err := health.Probe(t.Context(), srv.URL+"/readyz"); err != nil {
		t.Errorf("ready: %v", err)
	}
	if err := health.Probe(t.Context(), srv.URL+"/moved"); !errors.Is(err, health.ErrUnhealthy) {
		t.Errorf("redirect followed: %v", err)
	}
}
