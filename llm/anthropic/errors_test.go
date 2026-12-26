package anthropic_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
)

func TestErrorClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
		kind   core.ErrorKind
		typ    string
	}{
		{"auth", 401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, core.ErrorKindAuthentication, "authentication_error"},
		{"permission", 403, `{"type":"error","error":{"type":"permission_error","message":"no"}}`, core.ErrorKindPermission, "permission_error"},
		{"not_found", 404, `{"type":"error","error":{"type":"not_found_error","message":"model: x"}}`, core.ErrorKindNotFound, "not_found_error"},
		{"too_large", 413, `{"type":"error","error":{"type":"request_too_large","message":"big"}}`, core.ErrorKindContextLength, "request_too_large"},
		{"billing", 402, `{"type":"error","error":{"type":"billing_error","message":"credit balance is too low"}}`, core.ErrorKindQuotaExhausted, "billing_error"},
		{"rate_limit", 429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`, core.ErrorKindRateLimited, "rate_limit_error"},
		{"overloaded", 529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, core.ErrorKindOverloaded, "overloaded_error"},
		{"unavailable", 503, `{"type":"error","error":{"type":"api_error","message":"down"}}`, core.ErrorKindOverloaded, "api_error"},
		{"api_error", 500, `{"type":"error","error":{"type":"api_error","message":"boom"}}`, core.ErrorKindUpstream, "api_error"},
		{"gateway_timeout", 504, `{"type":"error","error":{"type":"timeout_error","message":"slow upstream"}}`, core.ErrorKindTimeout, "timeout_error"},
		{"prompt_too_long", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens > 200000 maximum"}}`, core.ErrorKindContextLength, "invalid_request_error"},
		{"invalid", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: required"}}`, core.ErrorKindInvalidRequest, "invalid_request_error"},
		{"html_body", 502, "<html>Bad gateway</html>", core.ErrorKindUpstream, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, opts := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			_, err := anthropic.New(opts...).Generate(t.Context(), userReq("x"))
			var ce *core.Error
			if !errors.As(err, &ce) {
				t.Fatalf("error = %v, want *core.Error", err)
			}
			if ce.Kind != tc.kind || ce.Status != tc.status || ce.Type != tc.typ || ce.Executed || ce.Provider != "anthropic" {
				t.Errorf("error = %+v, want kind %s status %d type %q", ce, tc.kind, tc.status, tc.typ)
			}
			if ce.Message == "" {
				t.Error("error has no message")
			}
		})
	}
}

func TestRetryAfterHTTPDate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	_, opts := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", now.Add(90*time.Second).Format(http.TimeFormat))
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`)
	})
	_, err := anthropic.New(append(opts, anthropic.WithClock(clock.NewFake(now)))...).Generate(t.Context(), userReq("x"))
	var ce *core.Error
	if !errors.As(err, &ce) || ce.RetryAfter != 90*time.Second || !ce.Retryable() {
		t.Errorf("error = %+v, want RetryAfter 90s and Retryable", ce)
	}
}

func TestKeyNeverInErrors(t *testing.T) {
	t.Parallel()
	const key = "sk-ant-very-secret-key-123"
	_, opts := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"bad key `+key+` from me"}}`)
	})
	c := anthropic.New(append(opts, anthropic.WithAPIKey(key))...)
	_, err := c.Generate(t.Context(), userReq("x"))
	if err == nil || strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error = %v, want the key scrubbed", err)
	}
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%v", *c)} {
		if strings.Contains(s, key) {
			t.Errorf("formatting leaked the key: %s", s)
		}
	}
}

func TestTransportErrors(t *testing.T) {
	t.Parallel()
	t.Run("refused_before_send", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.NotFoundHandler())
		url, hc := srv.URL, srv.Client()
		srv.Close()
		_, err := anthropic.New(anthropic.WithBaseURL(url), anthropic.WithHTTPClient(hc)).Generate(t.Context(), userReq("x"))
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindNetwork || ce.Executed || !ce.Retryable() {
			t.Errorf("error = %+v, want a retryable network error that was not executed", ce)
		}
	})
	t.Run("connection_dropped_after_send", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
		}))
		t.Cleanup(srv.Close)
		_, err := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(srv.Client())).Generate(t.Context(), userReq("x"))
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindNetwork || !ce.Executed || ce.Retryable() {
			t.Errorf("error = %+v, want an ambiguous network error (Executed)", ce)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		t.Parallel()
		// The bubble's clock only moves once every goroutine is blocked, so the
		// deadline passes after the server holds the request, never before.
		synctest.Test(t, func(t *testing.T) {
			var arrived atomic.Bool
			srv := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				arrived.Store(true)
				<-r.Context().Done()
			}))
			hc := srv.Client() // sets srv.URL
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithHTTPClient(hc)).Generate(ctx, userReq("x"))
			var ce *core.Error
			if !errors.As(err, &ce) || ce.Kind != core.ErrorKindTimeout || !ce.Executed {
				t.Errorf("error = %+v, want an ambiguous timeout", ce)
			}
			if !arrived.Load() {
				t.Error("the request did not reach the server")
			}
		})
	})
	t.Run("canceled_before_send", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := anthropic.New().Generate(ctx, userReq("x"))
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Executed || ce.Kind != core.ErrorKindCanceled {
			t.Errorf("error = %+v, want canceled and not executed", ce)
		}
	})
}

// Not parallel: the default client uses [http.DefaultTransport], whose idle
// connections every closing test server closes. A sequential test runs while
// the parallel ones are paused, so nothing else closes a server meanwhile.
//
//nolint:paralleltest // see above
func TestRedirectsNotFollowed(t *testing.T) {
	for _, name := range []string{"default_client", "own_client"} {
		t.Run(name, func(t *testing.T) {
			hit := make(chan string, 1)
			other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { hit <- r.Header.Get("x-api-key") }))
			t.Cleanup(other.Close)
			_, opts := serve(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			})
			if name == "default_client" {
				opts = []anthropic.Option{opts[0], opts[2]} // without WithHTTPClient
			}
			_, err := anthropic.New(opts...).Generate(t.Context(), userReq("x"))
			if err == nil {
				t.Error("a redirect response was accepted")
			}
			select {
			case k := <-hit:
				t.Errorf("the redirect was followed and sent key %q", k)
			default:
			}
		})
	}
}
