package anthropic_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
)

func contextWithDeadline(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(t.Context(), 100*time.Millisecond)
}

func TestInvalidOptions(t *testing.T) {
	t.Parallel()
	cases := map[string]anthropic.Option{
		"base_url_empty":    anthropic.WithBaseURL(""),
		"base_url_relative": anthropic.WithBaseURL("/v1"),
		"base_url_scheme":   anthropic.WithBaseURL("ftp://example.com"),
		"version_empty":     anthropic.WithVersion(""),
		"max_tokens_zero":   anthropic.WithDefaultMaxTokens(0),
		"http_client_nil":   anthropic.WithHTTPClient(nil),
		"logger_nil":        anthropic.WithLogger(nil),
		"clock_nil":         anthropic.WithClock(nil),
		"idle_negative":     anthropic.WithIdleTimeout(-1),
		"event_size_zero":   anthropic.WithMaxEventSize(0),
		"key_func_nil":      anthropic.WithKeyFunc(nil),
		"name_empty":        anthropic.WithName(""),
		"header_empty_name": anthropic.WithHeader("", "v"),
	}
	for name, opt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := anthropic.New(opt)
			_, err := c.Generate(t.Context(), userReq("x"))
			if !errors.Is(err, anthropic.ErrInvalidOption) || !errors.Is(err, core.ErrInvalidRequest) {
				t.Errorf("Generate error = %v, want ErrInvalidOption", err)
			}
			if _, err := core.Collect(c.Stream(t.Context(), userReq("x"))); !errors.Is(err, anthropic.ErrInvalidOption) {
				t.Errorf("Stream error = %v, want ErrInvalidOption", err)
			}
			if _, err := c.Models(t.Context()); !errors.Is(err, anthropic.ErrInvalidOption) {
				t.Errorf("Models error = %v, want ErrInvalidOption", err)
			}
		})
	}
}

func TestKeyFuncError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("vault down")
	rec := &recorder{}
	_, opts := serve(t, jsonReply(rec, okMessage))
	c := anthropic.New(opts[0], anthropic.WithKeyFunc(func(context.Context) (string, error) { return "", sentinel }))
	_, err := c.Generate(t.Context(), userReq("x"))
	if !errors.Is(err, core.ErrAuthentication) || !errors.Is(err, sentinel) || len(rec.bodies) != 0 {
		t.Errorf("error = %v, want authentication wrapping the cause, nothing sent", err)
	}
}

func TestNameAndNoKey(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, opts := serve(t, jsonReply(rec, okMessage))
	c := anthropic.New(opts[0], anthropic.WithName("deepseek"))
	if c.Name() != "deepseek" || anthropic.New().Name() != "anthropic" {
		t.Errorf("names = %q, %q", c.Name(), anthropic.New().Name())
	}
	if _, err := c.Generate(t.Context(), userReq("x")); err != nil {
		t.Fatal(err)
	}
	if _, h := rec.last(t); h.Get("x-api-key") != "" {
		t.Error("an x-api-key header was sent without a key")
	}
}

func TestModels(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, opts := serve(t, func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		if r.URL.Query().Get("after_id") == "" {
			_, _ = fmt.Fprint(w, `{"data":[{"id":"claude-a","display_name":"A","max_input_tokens":1000000,"max_tokens":128000,"capabilities":{"image_input":{"supported":true},"thinking":{"supported":false},"structured_outputs":{"supported":true}}}],"has_more":true,"last_id":"claude-a"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"data":[{"id":"claude-b","display_name":"B"}],"has_more":false,"last_id":"claude-b"}`)
	})
	models, err := anthropic.New(opts...).Models(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ID != "claude-a" || models[1].ID != "claude-b" {
		t.Fatalf("models = %+v", models)
	}
	a, b := models[0], models[1]
	if *a.ContextWindow != 1000000 || *a.MaxOutput != 128000 || a.Pricing != nil {
		t.Errorf("model a = %+v", a)
	}
	if a.Capabilities.Vision != core.Yes || a.Capabilities.Reasoning != core.No || a.Capabilities.StructuredOutput != core.Yes ||
		a.Capabilities.PDF != core.Unknown || a.Capabilities.Streaming != core.Yes {
		t.Errorf("capabilities a = %+v", a.Capabilities)
	}
	if b.Capabilities.Vision != core.Unknown || b.ContextWindow != nil {
		t.Errorf("model b = %+v, want unreported values unknown", b)
	}
	if len(rec.paths) != 2 || rec.paths[1] != "/v1/models?after_id=claude-a&limit=1000" {
		t.Errorf("paths = %v", rec.paths)
	}
	if _, h := rec.last(t); h.Get("Content-Type") != "" {
		t.Error("GET sent a Content-Type")
	}
}

func TestModelsError(t *testing.T) {
	t.Parallel()
	_, opts := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, "{}")
	})
	if _, err := anthropic.New(opts...).Models(t.Context()); !errors.Is(err, core.ErrAuthentication) {
		t.Errorf("error = %v, want authentication", err)
	}
}
