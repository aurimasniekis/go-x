package gemini_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/gemini"
)

func TestNewInvalidOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opt  gemini.Option
	}{
		{"key with newline", gemini.WithAPIKey("a\nb")},
		{"nil key func", gemini.WithKeyFunc(nil)},
		{"nil token func", gemini.WithBearerTokenFunc(nil)},
		{"relative base URL", gemini.WithBaseURL("example.com/api")},
		{"ftp base URL", gemini.WithBaseURL("ftp://example.com")},
		{"base URL with query", gemini.WithBaseURL("https://example.com/?a=b")},
		{"empty API version", gemini.WithAPIVersion("")},
		{"API version with slash", gemini.WithAPIVersion("v1/beta")},
		{"nil HTTP client", gemini.WithHTTPClient(nil)},
		{"nil clock", gemini.WithClock(nil)},
		{"zero event size", gemini.WithMaxEventSize(0)},
		{"negative idle timeout", gemini.WithStreamIdleTimeout(-time.Second)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if c, err := gemini.New(tc.opt); !errors.Is(err, gemini.ErrInvalidOption) || c != nil {
				t.Errorf("New = %v, %v; want nil and ErrInvalidOption", c, err)
			}
		})
	}
	if _, err := gemini.New(gemini.WithLogger(nil), gemini.WithStreamIdleTimeout(0), gemini.WithAPIVersion("v1")); err != nil {
		t.Errorf("valid options: %v", err)
	}
}

func TestZeroClient(t *testing.T) {
	t.Parallel()
	var c gemini.Client
	if c.Name() != "gemini" {
		t.Errorf("Name = %q", c.Name())
	}
	if _, err := c.Generate(t.Context(), &core.Request{}); !errors.Is(err, core.ErrInvalidRequest) {
		t.Errorf("Generate(invalid) = %v, want ErrInvalidRequest without any network access", err)
	}
	var _ core.Provider = &c
	var _ core.ModelLister = &c
}

func TestCredentials(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		opts       []gemini.Option
		wantKey    string
		wantBearer string
		wantErr    core.ErrorKind
	}{
		{"static key", nil, "test-key", "", ""},
		{"key function wins over key", []gemini.Option{gemini.WithKeyFunc(func(context.Context) (string, error) { return "from-func", nil })}, "from-func", "", ""},
		{"token function wins over all", []gemini.Option{
			gemini.WithKeyFunc(func(context.Context) (string, error) { return "from-func", nil }),
			gemini.WithBearerTokenFunc(func(context.Context) (string, error) { return "tok", nil }),
		}, "", "Bearer tok", ""},
		{"key function fails", []gemini.Option{gemini.WithKeyFunc(func(context.Context) (string, error) { return "", errors.New("vault down") })}, "", "", core.ErrorKindAuthentication},
		{"key with control characters", []gemini.Option{gemini.WithKeyFunc(func(context.Context) (string, error) { return "bad\nkey", nil })}, "", "", core.ErrorKindAuthentication},
		{"token with control characters", []gemini.Option{gemini.WithBearerTokenFunc(func(context.Context) (string, error) { return "bad\ttok", nil })}, "", "", core.ErrorKindAuthentication},
		{"token function returns nothing", []gemini.Option{gemini.WithBearerTokenFunc(func(context.Context) (string, error) { return "", nil })}, "", "", core.ErrorKindAuthentication},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, reply(okJSON, ""))
			_, err := a.client(t, tc.opts...).Generate(t.Context(), simpleRequest())
			if tc.wantErr != "" {
				if !errors.Is(err, tc.wantErr.Err()) || a.count() != 0 {
					t.Errorf("error = %v with %d requests, want kind %q and no request", err, a.count(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			h := a.last(t).Header
			if got := h.Get("x-goog-api-key"); got != tc.wantKey {
				t.Errorf("x-goog-api-key = %q, want %q", got, tc.wantKey)
			}
			if got := h.Get("Authorization"); got != tc.wantBearer {
				t.Errorf("Authorization = %q, want %q", got, tc.wantBearer)
			}
		})
	}
}

func TestNoCredentialsSendsNoAuthHeader(t *testing.T) {
	t.Parallel()
	a := newAPI(t, reply(okJSON, ""))
	c, err := gemini.New(gemini.WithBaseURL(a.srv.URL), gemini.WithAPIVersion("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Generate(t.Context(), simpleRequest()); err != nil {
		t.Fatal(err)
	}
	got := a.last(t)
	if got.Header.Get("x-goog-api-key") != "" || got.Header.Get("Authorization") != "" || !strings.HasPrefix(got.Path, "/v1/models/") {
		t.Errorf("request = %s %v, want no credentials and the v1 API version", got.Path, got.Header)
	}
}

func TestCredentialFunctionSeesContext(t *testing.T) {
	t.Parallel()
	a := newAPI(t, reply(okJSON, ""))
	ctx, cancel := context.WithCancel(t.Context())
	c := a.client(t, gemini.WithKeyFunc(func(ctx context.Context) (string, error) {
		cancel()
		return "", ctx.Err()
	}))
	_, err := c.Generate(ctx, simpleRequest())
	if !errors.Is(err, core.ErrCanceled) {
		t.Errorf("error = %v, want ErrCanceled", err)
	}
}

func TestAPIErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		status     int
		header     http.Header
		body       string
		wantKind   core.ErrorKind
		wantType   string
		wantRetry  time.Duration
		wantExec   bool
		wantInText string
	}{
		{
			"rate limit with RetryInfo", 429, nil,
			`{"error":{"code":429,"message":"Quota exceeded","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"12.5s"}]}}`,
			core.ErrorKindRateLimited, "RESOURCE_EXHAUSTED", 12500 * time.Millisecond, false, "Quota exceeded",
		},
		{
			"Retry-After header wins", 429,
			http.Header{"Retry-After": {"3"}},
			`{"error":{"code":429,"message":"slow","status":"RESOURCE_EXHAUSTED","details":[{"retryDelay":"30s"}]}}`,
			core.ErrorKindRateLimited, "RESOURCE_EXHAUSTED", 3 * time.Second, false, "",
		},
		{
			"Retry-After as a date", 503,
			http.Header{"Retry-After": {now.Add(90 * time.Second).Format(http.TimeFormat)}},
			`{"error":{"code":503,"message":"busy","status":"UNAVAILABLE"}}`,
			core.ErrorKindOverloaded, "UNAVAILABLE", 90 * time.Second, false, "",
		},
		{
			"invalid API key", 400, nil,
			`{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`,
			core.ErrorKindAuthentication, "INVALID_ARGUMENT", 0, false, "",
		},
		{
			"token limit", 400, nil,
			`{"error":{"code":400,"message":"The input token count (2000000) exceeds the maximum number of tokens allowed (1048576).","status":"INVALID_ARGUMENT"}}`,
			core.ErrorKindContextLength, "INVALID_ARGUMENT", 0, false, "",
		},
		{
			"location or billing", 400, nil,
			`{"error":{"code":400,"message":"User location is not supported for the API use.","status":"FAILED_PRECONDITION"}}`,
			core.ErrorKindPermission, "FAILED_PRECONDITION", 0, false, "",
		},
		{"permission", 403, nil, `{"error":{"code":403,"message":"no","status":"PERMISSION_DENIED"}}`, core.ErrorKindPermission, "PERMISSION_DENIED", 0, false, ""},
		{"unknown model", 404, nil, `{"error":{"code":404,"message":"models/x is not found","status":"NOT_FOUND"}}`, core.ErrorKindNotFound, "NOT_FOUND", 0, false, ""},
		{"deadline is ambiguous", 504, nil, `{"error":{"code":504,"message":"Deadline expired","status":"DEADLINE_EXCEEDED"}}`, core.ErrorKindTimeout, "DEADLINE_EXCEEDED", 0, true, ""},
		{"plain text body", 502, nil, "bad gateway from a proxy\n", core.ErrorKindUpstream, "", 0, false, "bad gateway"},
		{"empty body", 500, nil, "", core.ErrorKindUpstream, "", 0, false, ""},
		{"quota payment", 402, nil, `{"error":{"message":"pay up"}}`, core.ErrorKindQuotaExhausted, "", 0, false, "pay up"},
		{"redirect is not followed", 302, http.Header{"Location": {"http://example.invalid/"}}, "", core.ErrorKindProtocol, "", 0, false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
				maps.Copy(w.Header(), tc.header)
				writeJSON(w, tc.status, tc.body)
			})
			c := a.client(t, gemini.WithClock(func() time.Time { return now }))
			_, gerr := c.Generate(t.Context(), simpleRequest())
			_, serr := core.Collect(c.Stream(t.Context(), simpleRequest()))
			for label, err := range map[string]error{"Generate": gerr, "Stream": serr} {
				var ce *core.Error
				if !errors.As(err, &ce) {
					t.Fatalf("%s error = %v, want *core.Error", label, err)
				}
				if ce.Kind != tc.wantKind || ce.Type != tc.wantType || ce.RetryAfter != tc.wantRetry ||
					ce.Executed != tc.wantExec || ce.Status != tc.status {
					t.Errorf("%s = kind %q type %q retry %v executed %v status %d; want %q %q %v %v %d", label,
						ce.Kind, ce.Type, ce.RetryAfter, ce.Executed, ce.Status, tc.wantKind, tc.wantType, tc.wantRetry, tc.wantExec, tc.status)
				}
				if !strings.Contains(ce.Message, tc.wantInText) {
					t.Errorf("%s message = %q, want it to contain %q", label, ce.Message, tc.wantInText)
				}
			}
		})
	}
}

func TestErrorsHideCredentials(t *testing.T) {
	t.Parallel()
	const needle = "AIza-0123456789-example"
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 400, `{"error":{"code":400,"message":"bad key `+needle+`","status":"INVALID_ARGUMENT"}}`)
	})
	for name, opt := range map[string]gemini.Option{
		"key":   gemini.WithAPIKey(needle),
		"func":  gemini.WithKeyFunc(func(context.Context) (string, error) { return needle, nil }),
		"token": gemini.WithBearerTokenFunc(func(context.Context) (string, error) { return needle, nil }),
	} {
		_, err := a.client(t, opt).Generate(t.Context(), simpleRequest())
		if err == nil || strings.Contains(err.Error(), needle) || !strings.Contains(err.Error(), "[redacted]") {
			t.Errorf("%s: error = %v, want the needle redacted", name, err)
		}
	}
}

func TestTransportErrors(t *testing.T) {
	t.Parallel()
	t.Run("connection refused is not executed", func(t *testing.T) {
		t.Parallel()
		a := newAPI(t, reply(okJSON, ""))
		c := a.client(t)
		a.srv.Close() // nothing listens on the address any more
		_, err := c.Generate(t.Context(), simpleRequest())
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindNetwork || ce.Executed || !ce.Retryable() {
			t.Errorf("error = %v, want a retryable network error that was not executed", err)
		}
	})
	t.Run("connection dropped mid-body is executed", func(t *testing.T) {
		t.Parallel()
		a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"cand`))
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		})
		_, err := a.client(t).Generate(t.Context(), simpleRequest())
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindNetwork || !ce.Executed || ce.Retryable() {
			t.Errorf("error = %v, want an ambiguous network error", err)
		}
	})
	t.Run("deadline is a timeout", func(t *testing.T) {
		t.Parallel()
		a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := a.client(t).Generate(ctx, simpleRequest())
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Kind != core.ErrorKindTimeout || !ce.Executed {
			t.Errorf("error = %v, want an ambiguous timeout", err)
		}
	})
	t.Run("cancel before the reply", func(t *testing.T) {
		t.Parallel()
		arrived := make(chan struct{})
		a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
			close(arrived)
			<-r.Context().Done()
		})
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			<-arrived
			cancel()
		}()
		_, err := a.client(t).Generate(ctx, simpleRequest())
		if !errors.Is(err, core.ErrCanceled) {
			t.Errorf("error = %v, want ErrCanceled", err)
		}
	})
}

func TestStreamIdleTimeout(t *testing.T) {
	t.Parallel()
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, "data: "+`{"candidates":[{"content":{"parts":[{"text":"hi"}]}}]}`+"\n\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	events, err := streamAll(t, a.client(t, gemini.WithStreamIdleTimeout(100*time.Millisecond)), simpleRequest())
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindTimeout || !ce.Executed {
		t.Fatalf("error = %v, want an ambiguous timeout", err)
	}
	if len(events) == 0 {
		t.Error("no events before the idle timeout")
	}
}

func TestModels(t *testing.T) {
	t.Parallel()
	pages := map[string]string{
		"": `{"models":[
			{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","inputTokenLimit":1048576,"outputTokenLimit":65536,"supportedGenerationMethods":["generateContent","countTokens"],"thinking":true},
			{"name":"models/text-embedding-004","displayName":"Embedding","supportedGenerationMethods":["embedContent"]}],
			"nextPageToken":"p2"}`,
		"p2": `{"models":[{"name":"models/gemini-2.5-flash","displayName":"Gemini 2.5 Flash"}]}`,
	}
	a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.Query().Get("pageToken")]
		if !ok || r.Method != http.MethodGet || r.URL.Path != "/v1beta/models" {
			writeJSON(w, 404, `{"error":{"code":404,"message":"nope","status":"NOT_FOUND"}}`)
			return
		}
		writeJSON(w, 200, body)
	})
	models, err := a.client(t).Models(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("%d models, want 2 (the embedding model is skipped): %+v", len(models), models)
	}
	pro := models[0]
	if pro.ID != "gemini-2.5-pro" || pro.DisplayName != "Gemini 2.5 Pro" || *pro.ContextWindow != 1048576 || *pro.MaxOutput != 65536 ||
		pro.Capabilities.Reasoning != core.Yes || pro.Capabilities.Streaming != core.Yes || pro.Capabilities.Vision != core.Unknown || pro.Pricing != nil {
		t.Errorf("model = %+v", pro)
	}
	flash := models[1]
	if flash.ID != "gemini-2.5-flash" || flash.ContextWindow != nil || flash.Capabilities.Reasoning != core.Unknown {
		t.Errorf("model = %+v", flash)
	}
}

func TestModelsFailures(t *testing.T) {
	t.Parallel()
	t.Run("http error", func(t *testing.T) {
		t.Parallel()
		a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 403, `{"error":{"code":403,"message":"no","status":"PERMISSION_DENIED"}}`)
		})
		if _, err := a.client(t).Models(t.Context()); !errors.Is(err, core.ErrPermission) {
			t.Errorf("error = %v, want ErrPermission", err)
		}
	})
	t.Run("malformed", func(t *testing.T) {
		t.Parallel()
		a := newAPI(t, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, "[") })
		if _, err := a.client(t).Models(t.Context()); !errors.Is(err, core.ErrProtocol) {
			t.Errorf("error = %v, want ErrProtocol", err)
		}
	})
	t.Run("endless pages", func(t *testing.T) {
		t.Parallel()
		a := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, fmt.Sprintf(`{"models":[],"nextPageToken":"t%d"}`, time.Now().UnixNano()))
		})
		if _, err := a.client(t).Models(t.Context()); !errors.Is(err, core.ErrProtocol) {
			t.Errorf("error = %v, want ErrProtocol after the page limit", err)
		}
	})
}

func TestCustomHTTPClient(t *testing.T) {
	t.Parallel()
	a := newAPI(t, reply(okJSON, ""))
	used := false
	hc := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		used = true
		return http.DefaultTransport.RoundTrip(r)
	})}
	if _, err := a.client(t, gemini.WithHTTPClient(hc)).Generate(t.Context(), simpleRequest()); err != nil || !used {
		t.Errorf("Generate = %v, custom client used: %v", err, used)
	}
}

func TestCustomHTTPClientDoesNotLeakKeyOnRedirect(t *testing.T) {
	t.Parallel()
	target := newAPI(t, reply(okJSON, ""))
	src := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target.srv.URL+r.URL.Path)
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	hc := &http.Client{Timeout: 5 * time.Second}
	_, err := src.client(t, gemini.WithHTTPClient(hc)).Generate(t.Context(), simpleRequest())
	if err == nil {
		t.Error("Generate followed a redirect or hid it, want an error")
	}
	if n := target.count(); n != 0 {
		t.Errorf("the redirect target received %d requests, want 0", n)
	}
}

func TestStreamIdleTimeoutIgnoresConsumerTime(t *testing.T) {
	t.Parallel()
	a := newAPI(t, reply("", fixture(t, "stream_text_then_call.sse")))
	n := 0
	for _, err := range a.client(t, gemini.WithStreamIdleTimeout(50*time.Millisecond)).Stream(t.Context(), simpleRequest()) {
		if err != nil {
			t.Fatalf("a slow consumer failed a healthy stream: %v", err)
		}
		n++
		time.Sleep(80 * time.Millisecond)
	}
	if n < 3 {
		t.Errorf("%d events, want the whole stream", n)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientDoesNotPrintAPIKey(t *testing.T) {
	t.Parallel()
	const key = "AIza-test-key-must-not-print"
	c, err := gemini.New(gemini.WithAPIKey(key))
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("client", "client", c)
	tests := []struct {
		name string
		got  string
	}{
		{"%v", fmt.Sprintf("%v", c)},
		{"%+v", fmt.Sprintf("%+v", c)},
		{"%#v", fmt.Sprintf("%#v", c)},
		{"%s", fmt.Sprintf("%s", c)},
		{"slog JSON", logged.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(tt.got, key) {
				t.Fatalf("output leaks the API key: %q", tt.got)
			}
			if !strings.Contains(tt.got, "[REDACTED]") {
				t.Fatalf("output lacks the redaction marker: %q", tt.got)
			}
		})
	}
}
