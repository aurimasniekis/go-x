package openaichat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openaichat"
)

func statusHandler(status int, header http.Header, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for k, vs := range header {
			maps.Copy(w.Header(), http.Header{k: vs})
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	})
}

func TestHTTPErrors(t *testing.T) {
	t.Parallel()
	date := fixedNow.Add(90 * time.Second).UTC().Format(http.TimeFormat)
	tests := []struct {
		name       string
		status     int
		header     http.Header
		body       string
		kind       core.ErrorKind
		typ        string
		retryAfter time.Duration
		msg        string
	}{
		{
			name: "context length by code", status: 400, kind: core.ErrorKindContextLength, typ: "invalid_request_error",
			body: `{"error":{"message":"This model's maximum context length is 8192 tokens.","type":"invalid_request_error","code":"context_length_exceeded"}}`,
		},
		{
			name: "context length by message", status: 400, kind: core.ErrorKindContextLength, typ: "invalid_request_error",
			body: `{"error":{"message":"Input is too many tokens for the context length","type":"invalid_request_error"}}`,
		},
		{
			name: "quota on 429", status: 429, kind: core.ErrorKindQuotaExhausted, typ: "insufficient_quota",
			body: `{"error":{"message":"You exceeded your current quota.","type":"insufficient_quota","code":"insufficient_quota"}}`,
		},
		{
			name: "payment required", status: 402, kind: core.ErrorKindQuotaExhausted, typ: "",
			body: `{"error":{"message":"Insufficient Balance"}}`,
		},
		{
			name: "content filter", status: 400, kind: core.ErrorKindContentFilter, typ: "content_filter",
			body: `{"error":{"message":"Blocked.","code":"content_filter"}}`,
		},
		{
			name: "rate limit with Retry-After seconds", status: 429, header: http.Header{"Retry-After": {"12"}}, kind: core.ErrorKindRateLimited,
			typ: "rate_limit_exceeded", retryAfter: 12 * time.Second, body: `{"error":{"message":"Slow down","type":"rate_limit_exceeded"}}`,
		},
		{
			name: "Retry-After as a date", status: 429, header: http.Header{"Retry-After": {date}}, kind: core.ErrorKindRateLimited,
			retryAfter: 90 * time.Second, body: `{"error":{"message":"Slow down"}}`,
		},
		{name: "forbidden", status: 403, kind: core.ErrorKindPermission, body: `{"error":{"message":"No access"}}`},
		{name: "model not found", status: 404, kind: core.ErrorKindNotFound, body: `{"error":{"message":"The model does not exist"}}`},
		{name: "unavailable", status: 503, kind: core.ErrorKindOverloaded, body: `{"error":{"message":"busy"}}`},
		{name: "string error body", status: 500, kind: core.ErrorKindUpstream, msg: "model crashed", body: `{"error":"model crashed"}`},
		{
			name: "flat vLLM body", status: 400, kind: core.ErrorKindInvalidRequest, msg: "bad field", typ: "BadRequestError",
			body: `{"object":"error","message":"bad field","type":"BadRequestError","code":400}`,
		},
		{name: "plain text body", status: 502, kind: core.ErrorKindUpstream, msg: "Bad Gateway from proxy", body: "Bad Gateway from proxy"},
		{name: "empty body", status: 500, kind: core.ErrorKindUpstream, msg: "Internal Server Error", body: ""},
		{name: "redirect is not followed", status: 302, header: http.Header{"Location": {"http://127.0.0.1:1/"}}, kind: core.ErrorKindProtocol, body: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newClient(t, openaichat.OpenAI(), statusHandler(tt.status, tt.header, tt.body))
			_, err := c.Generate(t.Context(), simpleRequest())
			var ce *core.Error
			if !errors.As(err, &ce) {
				t.Fatalf("error = %v, want *core.Error", err)
			}
			if ce.Kind != tt.kind || ce.Status != tt.status || ce.Type != tt.typ || ce.RetryAfter != tt.retryAfter || ce.Executed {
				t.Errorf("error = {kind %q status %d type %q retry %v executed %v}, want {%q %d %q %v false}",
					ce.Kind, ce.Status, ce.Type, ce.RetryAfter, ce.Executed, tt.kind, tt.status, tt.typ, tt.retryAfter)
			}
			if tt.msg != "" && ce.Message != tt.msg {
				t.Errorf("message = %q, want %q", ce.Message, tt.msg)
			}
		})
	}
}

func TestErrorMessageIsScrubbedAndBounded(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 3000)
	c := newClient(t, openaichat.OpenAI(), statusHandler(401, nil, `{"error":{"message":"bad key test-key `+long+`"}}`))
	_, err := c.Generate(t.Context(), simpleRequest())
	var ce *core.Error
	if !errors.As(err, &ce) {
		t.Fatal(err)
	}
	if strings.Contains(ce.Message, "test-key") || !strings.Contains(ce.Message, "[redacted]") {
		t.Errorf("message = %.60q..., want the key redacted", ce.Message)
	}
	if len(ce.Message) > 2010 || !strings.HasSuffix(ce.Message, "...") {
		t.Errorf("message has %d bytes, want it cut near 2000 with an ellipsis", len(ce.Message))
	}
}

func TestRateLimitHeaders(t *testing.T) {
	t.Parallel()
	h := http.Header{
		"X-Ratelimit-Limit-Requests": {"500"}, "X-Ratelimit-Remaining-Requests": {"499"}, "X-Ratelimit-Reset-Requests": {"1m30s"},
		"X-Ratelimit-Limit-Tokens": {"30000"}, "X-Ratelimit-Remaining-Tokens": {"29000"}, "X-Ratelimit-Reset-Tokens": {"20ms"},
		"Content-Type": {"application/json"},
	}
	c := newClient(t, openaichat.OpenAI(), statusHandler(200, h, `{"id":"x","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	resp, err := c.Generate(t.Context(), simpleRequest())
	if err != nil {
		t.Fatal(err)
	}
	rl := resp.RateLimits
	if rl == nil || *rl.RequestsLimit != 500 || *rl.RequestsRemaining != 499 || *rl.TokensLimit != 30000 || *rl.TokensRemaining != 29000 {
		t.Fatalf("RateLimits = %+v", rl)
	}
	if want := fixedNow.Add(90 * time.Second); !rl.RequestsReset.Equal(want) {
		t.Errorf("RequestsReset = %v, want %v", rl.RequestsReset, want)
	}
	if want := fixedNow.Add(20 * time.Millisecond); !rl.TokensReset.Equal(want) {
		t.Errorf("TokensReset = %v, want %v", rl.TokensReset, want)
	}

	c = newClient(t, openaichat.OpenAI(), statusHandler(200, http.Header{"Content-Type": {"application/json"}},
		`{"id":"x","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	resp, err = c.Generate(t.Context(), simpleRequest())
	if err != nil || resp.RateLimits != nil {
		t.Errorf("RateLimits = %+v (%v), want nil without headers", resp.RateLimits, err)
	}
}

func TestStreamStartCarriesLossesAndLimits(t *testing.T) {
	t.Parallel()
	h := http.Header{"Content-Type": {"text/event-stream"}, "X-Ratelimit-Remaining-Requests": {"7"}}
	c := newClient(t, openaichat.OpenAI(), statusHandler(200, h, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	req := simpleRequest()
	req.TopK = new(3)
	resp, err := core.Collect(c.Stream(t.Context(), req))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Losses) != 1 || resp.Losses[0].Feature != "top_k" {
		t.Errorf("Losses = %+v, want top_k", resp.Losses)
	}
	if resp.RateLimits == nil || *resp.RateLimits.RequestsRemaining != 7 {
		t.Errorf("RateLimits = %+v", resp.RateLimits)
	}
}

func TestKeyHandling(t *testing.T) {
	t.Parallel()
	newHandler := func(hits *atomic.Int32) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Errorf("Authorization = %q, want none", r.Header.Get("Authorization"))
			}
			w.WriteHeader(http.StatusInternalServerError)
		})
	}
	t.Run("missing key when required", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		srv := httptest.NewServer(newHandler(&hits))
		t.Cleanup(srv.Close)
		c, err := openaichat.New(openaichat.WithDialect(openaichat.OpenAI()), openaichat.WithBaseURL(srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Generate(t.Context(), simpleRequest())
		if !errors.Is(err, core.ErrAuthentication) {
			t.Errorf("error = %v, want an authentication error", err)
		}
		if hits.Load() != 0 {
			t.Error("a call without a key reached the server")
		}
	})
	t.Run("no key needed locally", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		c := newClient(t, openaichat.Ollama(), newHandler(&hits), openaichat.WithAPIKey(""))
		_, err := c.Generate(t.Context(), simpleRequest())
		if !errors.Is(err, core.ErrUpstream) {
			t.Errorf("error = %v, want the server's 500 (so the call was made without a key)", err)
		}
	})
	t.Run("key function wins and errors are authentication errors", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("vault down")
		var hits atomic.Int32
		c := newClient(t, openaichat.OpenAI(), newHandler(&hits), openaichat.WithKeyFunc(func(context.Context) (string, error) { return "", boom }))
		_, err := c.Generate(t.Context(), simpleRequest())
		if !errors.Is(err, core.ErrAuthentication) || !errors.Is(err, boom) {
			t.Errorf("error = %v, want an authentication error wrapping the vault error", err)
		}
		_, err = core.Collect(c.Stream(t.Context(), simpleRequest()))
		if !errors.Is(err, core.ErrAuthentication) {
			t.Errorf("Stream error = %v, want an authentication error", err)
		}
	})
	t.Run("key function value is sent", func(t *testing.T) {
		t.Parallel()
		var got string
		c := newClient(t, openaichat.OpenAI(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusInternalServerError)
		}), openaichat.WithKeyFunc(func(context.Context) (string, error) { return "rotated", nil }))
		_, _ = c.Generate(t.Context(), simpleRequest())
		if got != "Bearer rotated" {
			t.Errorf("Authorization = %q", got)
		}
	})
}

func TestTransportFailures(t *testing.T) {
	t.Parallel()
	t.Run("connection refused is not executed", func(t *testing.T) {
		t.Parallel()
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		_ = l.Close()
		c, err := openaichat.New(openaichat.WithDialect(openaichat.Ollama()), openaichat.WithBaseURL("http://"+addr+"/v1"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Generate(t.Context(), simpleRequest())
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindNetwork || ce.Executed {
			t.Errorf("error = %v, want a network error with Executed false", err)
		}
		if !ce.Retryable() {
			t.Error("a refused connection should be retryable")
		}
	})
	t.Run("deadline while waiting is a timeout and executed", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, openaichat.OpenAI(), http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body) // lets the server notice the client leaving
			<-r.Context().Done()
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := c.Generate(ctx, simpleRequest())
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindTimeout || !ce.Executed || ce.Retryable() {
			t.Errorf("error = %v, want a timeout marked executed (not retryable)", err)
		}
	})
	t.Run("connection dropped mid-stream", func(t *testing.T) {
		t.Parallel()
		c := newClient(t, openaichat.OpenAI(), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Content-Length", "1000")
			_, _ = fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		}))
		_, err := core.Collect(c.Stream(t.Context(), simpleRequest()))
		var ce *core.Error
		if !errors.As(err, &ce) || !ce.Executed {
			t.Errorf("error = %v, want an executed failure", err)
		}
	})
	t.Run("oversized event", func(t *testing.T) {
		t.Parallel()
		big := strings.Repeat("x", 5000)
		c := newClient(t, openaichat.OpenAI(), statusHandler(200, http.Header{"Content-Type": {"text/event-stream"}},
			"data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\""+big+"\"}}]}\n\n"), openaichat.WithMaxEventSize(1000))
		_, err := core.Collect(c.Stream(t.Context(), simpleRequest()))
		if !errors.Is(err, core.ErrProtocol) {
			t.Errorf("error = %v, want a protocol error", err)
		}
	})
}

func TestNewOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []openaichat.Option
		ok   bool
	}{
		{"no base URL for the zero dialect", nil, false},
		{"preset has a base URL", []openaichat.Option{openaichat.WithDialect(openaichat.DeepSeek())}, true},
		{"relative URL", []openaichat.Option{openaichat.WithBaseURL("/v1")}, false},
		{"unsupported scheme", []openaichat.Option{openaichat.WithBaseURL("ftp://example.com")}, false},
		{"bad event size", []openaichat.Option{openaichat.WithBaseURL("http://localhost"), openaichat.WithMaxEventSize(0)}, false},
		{"trailing slash", []openaichat.Option{openaichat.WithBaseURL("http://localhost:1/v1/")}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := openaichat.New(tt.opts...)
			if (err == nil) != tt.ok || (err != nil && !errors.Is(err, openaichat.ErrInvalidOption)) {
				t.Errorf("New error = %v, want ok=%v and ErrInvalidOption on failure", err, tt.ok)
			}
		})
	}
}

func TestNamesAndDialects(t *testing.T) {
	t.Parallel()
	c, err := openaichat.New(openaichat.WithBaseURL("http://localhost"))
	if err != nil || c.Name() != "openaichat" {
		t.Errorf("Name() = %q (%v), want openaichat for the zero dialect", c.Name(), err)
	}
	for _, name := range []string{"openai", "deepseek", "openrouter", "xai", "ollama", "vllm", "lmstudio"} {
		d, ok := openaichat.DialectByName(" " + strings.ToUpper(name))
		if !ok || d.Name != name || d.BaseURL == "" {
			t.Errorf("DialectByName(%q) = %+v, %v", name, d, ok)
		}
	}
	if _, ok := openaichat.DialectByName("nope"); ok {
		t.Error("DialectByName(nope) found a dialect")
	}
}

func TestLoggerNeverSeesTheKey(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := newClient(t, openaichat.OpenAI(), statusHandler(200, http.Header{"Content-Type": {"application/json"}},
		`{"id":"x","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`), openaichat.WithLogger(log))
	if _, err := c.Generate(t.Context(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "status=200") || strings.Contains(out, "test-key") {
		t.Errorf("log = %q, want a status line without the key", out)
	}
}

func TestDeepSeekEffortLevels(t *testing.T) {
	t.Parallel()
	for effort, want := range map[core.Effort]string{
		core.EffortMinimal: "low", core.EffortLow: "low", core.EffortMedium: "high", core.EffortHigh: "high", core.EffortXHigh: "max",
	} {
		rec := &capture{}
		c := newClient(t, openaichat.DeepSeek(), rec)
		req := simpleRequest()
		req.Reasoning = &core.ReasoningConfig{Effort: effort}
		if _, err := c.Generate(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		var body struct {
			Effort string `json:"reasoning_effort"`
		}
		if err := json.Unmarshal(rec.Body(), &body); err != nil || body.Effort != want {
			t.Errorf("effort %q sent as %q (%v), want %q", effort, body.Effort, err, want)
		}
	}
}
