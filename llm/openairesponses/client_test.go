package openairesponses_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

func okHandler(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte(`{"id":"r","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`))
}

func TestInvalidOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opt  openairesponses.Option
	}{
		{"empty_key", openairesponses.WithAPIKey("")},
		{"nil_keyfunc", openairesponses.WithKeyFunc(nil)},
		{"relative_url", openairesponses.WithBaseURL("/v1")},
		{"ftp_url", openairesponses.WithBaseURL("ftp://example.com")},
		{"nil_client", openairesponses.WithHTTPClient(nil)},
		{"nil_clock", openairesponses.WithClock(nil)},
		{"empty_name", openairesponses.WithName("")},
		{"zero_event_size", openairesponses.WithMaxEventSize(0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := openairesponses.New(tt.opt)
			if _, err := c.Generate(t.Context(), request("x")); !errors.Is(err, openairesponses.ErrInvalidOption) || !errors.Is(err, core.ErrInvalidRequest) {
				t.Errorf("Generate error = %v, want ErrInvalidOption and ErrInvalidRequest", err)
			}
			if _, err := core.Collect(c.Stream(t.Context(), request("x"))); !errors.Is(err, openairesponses.ErrInvalidOption) {
				t.Errorf("Stream error = %v, want ErrInvalidOption", err)
			}
			if _, err := c.Models(t.Context()); !errors.Is(err, openairesponses.ErrInvalidOption) {
				t.Errorf("Models error = %v, want ErrInvalidOption", err)
			}
		})
	}
}

func TestDefaults(t *testing.T) {
	t.Parallel()
	c := openairesponses.New()
	if c.Name() != "openai" || openairesponses.DefaultBaseURL != "https://api.openai.com/v1" {
		t.Errorf("defaults = %q %q", c.Name(), openairesponses.DefaultBaseURL)
	}
	var _ core.Provider = c
	var _ core.ModelLister = c
	if openairesponses.New(nil, openairesponses.WithName("codex")).Name() != "codex" {
		t.Error("WithName ignored")
	}
}

func TestHeadersAndAuth(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, okHandler)
	p := newProvider(srv,
		openairesponses.WithAPIKey("static-key"),
		openairesponses.WithHeaders(http.Header{
			"X-Gateway": {"a", "b"}, "Authorization": {"Bearer evil"}, "Content-Type": {"text/plain"},
		}),
	)
	if _, err := p.Generate(t.Context(), request("x")); err != nil {
		t.Fatal(err)
	}
	h := srv.heads[0]
	if h.Get("Authorization") != "Bearer static-key" || h.Get("Content-Type") != "application/json" || len(h.Values("X-Gateway")) != 2 {
		t.Errorf("headers = %v", h)
	}
}

func TestNoKeyNoAuthorizationHeader(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, okHandler)
	if _, err := newProvider(srv).Generate(t.Context(), request("x")); err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.heads[0]["Authorization"]; ok {
		t.Error("an Authorization header was sent without a key")
	}
}

func TestKeyFunc(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, okHandler)
	n := 0
	p := newProvider(srv,
		openairesponses.WithAPIKey("ignored"),
		openairesponses.WithKeyFunc(func(context.Context) (string, error) {
			n++
			return "rotated-" + string(rune('0'+n)), nil
		}))
	for range 2 {
		if _, err := p.Generate(t.Context(), request("x")); err != nil {
			t.Fatal(err)
		}
	}
	if srv.heads[0].Get("Authorization") != "Bearer rotated-1" || srv.heads[1].Get("Authorization") != "Bearer rotated-2" {
		t.Errorf("auth headers = %q, %q", srv.heads[0].Get("Authorization"), srv.heads[1].Get("Authorization"))
	}
}

func TestKeyFuncFailure(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, okHandler)
	boom := errors.New("vault sealed")
	p := newProvider(srv, openairesponses.WithKeyFunc(func(context.Context) (string, error) { return "", boom }))
	_, err := p.Generate(t.Context(), request("x"))
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindAuthentication || ce.Executed || !errors.Is(err, boom) {
		t.Errorf("error = %v, want authentication wrapping the key error", err)
	}
	if len(srv.bodies) != 0 {
		t.Error("a request was sent without a key")
	}
}

func TestInvalidRequestIsNamedAfterProvider(t *testing.T) {
	t.Parallel()
	_, err := openairesponses.New(openairesponses.WithName("mine")).Generate(t.Context(), &core.Request{})
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Provider != "mine" || ce.Kind != core.ErrorKindInvalidRequest {
		t.Errorf("error = %v", err)
	}
}

func TestModels(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/models" {
			t.Errorf("request = %s %s, want GET /models", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"model-a"},{"id":"model-b"}]}`))
	})
	models, err := newProvider(srv).Models(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "model-a" || models[1].ID != "model-b" || models[0].Capabilities != (core.Capabilities{}) {
		t.Errorf("models = %+v, want two IDs and unknown capabilities", models)
	}
}

func TestModelsErrors(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	if _, err := newProvider(srv).Models(t.Context()); !errors.Is(err, core.ErrAuthentication) {
		t.Errorf("error = %v, want authentication", err)
	}
	bad := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("nope")) })
	if _, err := newProvider(bad).Models(t.Context()); !errors.Is(err, core.ErrProtocol) {
		t.Errorf("error = %v, want protocol", err)
	}
}

func TestBaseURLTrailingSlashAndHTTPClient(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("path = %q, want /v1/responses", r.URL.Path)
		}
		okHandler(w, r)
	})
	used := false
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used = true
		return http.DefaultTransport.RoundTrip(r)
	})}
	p := openairesponses.New(openairesponses.WithBaseURL(srv.URL+"/v1/"), openairesponses.WithHTTPClient(hc),
		openairesponses.WithLogger(slog.New(slog.DiscardHandler)))
	if _, err := p.Generate(t.Context(), request("x")); err != nil {
		t.Fatal(err)
	}
	if !used {
		t.Error("the custom HTTP client was not used")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	_, err := newProvider(srv, openairesponses.WithAPIKey("k")).Generate(t.Context(), request("x"))
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Status != http.StatusTemporaryRedirect {
		t.Errorf("error = %v, want the redirect reported, not followed", err)
	}
	if len(srv.bodies) != 1 {
		t.Errorf("%d requests, want 1", len(srv.bodies))
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	srv := newRecorder(t, okHandler)
	p := newProvider(srv, openairesponses.WithAPIKey("k"))
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if resp, err := p.Generate(context.Background(), request("x")); err != nil || resp.Text() != "ok" {
				t.Errorf("Generate = %v, %v", resp, err)
			}
		})
	}
	wg.Wait()
}
