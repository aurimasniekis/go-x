package telegram_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram"
)

func TestAPIErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		status     int
		header     http.Header
		body       string
		code       int
		is         error
		permanent  bool
		retryAfter time.Duration
		limited    bool
		migrate    int64
		descHas    string
	}{
		{
			name: "bad request", status: 400,
			body: `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`,
			code: 400, permanent: true, descHas: "chat not found",
		},
		{
			name: "not modified", status: 400,
			body: `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified: specified new message content is exactly the same"}`,
			code: 400, is: telegram.ErrNotModified, permanent: true,
		},
		{
			name: "unauthorized", status: 401,
			body: `{"ok":false,"error_code":401,"description":"Unauthorized"}`,
			code: 401, is: telegram.ErrUnauthorized, permanent: true,
		},
		{
			name: "forbidden", status: 403,
			body: `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`,
			code: 403, is: telegram.ErrForbidden, permanent: true,
		},
		{
			name: "conflict", status: 409,
			body: `{"ok":false,"error_code":409,"description":"Conflict: can't use getUpdates method while webhook is active"}`,
			code: 409, is: telegram.ErrConflict, permanent: true,
		},
		{
			name: "rate limited", status: 429,
			body: `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 17","parameters":{"retry_after":17}}`,
			code: 429, is: telegram.ErrRateLimited, retryAfter: 17 * time.Second, limited: true,
		},
		{
			name: "rate limited header", status: 429, header: http.Header{"Retry-After": {" 9 "}},
			body: `{"ok":false,"error_code":429,"description":"Too Many Requests"}`,
			code: 429, is: telegram.ErrRateLimited, retryAfter: 9 * time.Second, limited: true,
		},
		{
			name: "rate limited no delay", status: 429, header: http.Header{"Retry-After": {"soon"}},
			body: `{"ok":false,"error_code":429,"parameters":{"retry_after":-3}}`,
			code: 429, is: telegram.ErrRateLimited, limited: true,
		},
		{
			name: "migrated", status: 400,
			body: `{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-1001234}}`,
			code: 400, permanent: true, migrate: -1001234,
		},
		{
			name: "server error", status: 502,
			body: `{"ok":false,"error_code":502,"description":"Bad Gateway"}`,
			code: 502,
		},
		{
			name: "code from status", status: 404,
			body: `{"ok":false,"description":"Not Found"}`,
			code: 404, permanent: true,
		},
		{
			name: "html error page", status: 502,
			body: "<html><body>bad gateway</body></html>",
			code: 502, descHas: "not a Bot API answer",
		},
		{
			name: "html not found", status: 404,
			body: "<html>404</html>",
			code: 404, permanent: true,
		},
		{
			name: "bad result", status: 200,
			body: `{"ok":true,"result":"not a user"}`,
			code: 200, descHas: "cannot decode result",
		},
		{
			name: "description with token", status: 400,
			body: `{"ok":false,"error_code":400,"description":"bad url https://api.example/bot` + fakeToken() + `/x and ` + fakeSecret() + `"}`,
			code: 400, permanent: true, descHas: "[REDACTED]",
		},
		{
			name: "control characters", status: 400,
			body: `{"ok":false,"error_code":400,"description":"line1\nline2\t"}`,
			code: 400, permanent: true, descHas: "line1 line2 ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
				r := respond(tt.status, tt.body)
				maps.Copy(r.Header, tt.header)
				return r, nil
			}}
			_, err := newClient(t, rt).GetMe(t.Context())
			e, ok := errors.AsType[*telegram.Error](err)
			if !ok {
				t.Fatalf("err = %T %v; want *Error", err, err)
			}
			if e.Method != "getMe" || e.Code != tt.code || e.MigrateToChatID != tt.migrate {
				t.Fatalf("error = %+v", e)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Fatalf("errors.Is(%v, %v) = false", err, tt.is)
			}
			for _, other := range []error{telegram.ErrUnauthorized, telegram.ErrForbidden, telegram.ErrConflict, telegram.ErrRateLimited, telegram.ErrNotModified, telegram.ErrInvalidRequest} {
				if !errors.Is(tt.is, other) && errors.Is(err, other) {
					t.Fatalf("errors.Is(%v, %v) = true", err, other)
				}
			}
			if got := telegram.IsPermanent(err); got != tt.permanent {
				t.Fatalf("IsPermanent = %v, want %v", got, tt.permanent)
			}
			d, limited := telegram.RetryAfter(err)
			if limited != tt.limited || d != tt.retryAfter {
				t.Fatalf("RetryAfter = %v, %v; want %v, %v", d, limited, tt.retryAfter, tt.limited)
			}
			if !strings.Contains(e.Description, tt.descHas) {
				t.Fatalf("description %q lacks %q", e.Description, tt.descHas)
			}
			if !strings.HasPrefix(err.Error(), fmt.Sprintf("telegram: getMe: %d", tt.code)) {
				t.Fatalf("Error() = %q", err.Error())
			}
			assertNoSecret(t, err.Error())
		})
	}
}

func TestErrorText(t *testing.T) {
	t.Parallel()
	e := &telegram.Error{Method: "sendMessage", Code: 400}
	if got := e.Error(); got != "telegram: sendMessage: 400" {
		t.Fatalf("Error() = %q", got)
	}
	e.Description = "Bad Request"
	if got := e.Error(); got != "telegram: sendMessage: 400 Bad Request" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestLongDescription(t *testing.T) {
	t.Parallel()
	desc := strings.Repeat("ä", 400) + fakeToken()
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		return respond(400, `{"ok":false,"error_code":400,"description":"`+desc+`"}`), nil
	}}
	_, err := newClient(t, rt).GetMe(t.Context())
	e, ok := errors.AsType[*telegram.Error](err)
	if !ok || !strings.HasSuffix(e.Description, "...") {
		t.Fatalf("err = %v", err)
	}
	// The 256-byte bound includes the "..." marker: 126 two-byte runes
	// (252 bytes) plus the marker, cut before a rune that would not fit.
	if len(e.Description) > 256 {
		t.Fatalf("description is %d bytes; want at most 256", len(e.Description))
	}
	if want := strings.Repeat("ä", 126) + "..."; e.Description != want {
		t.Fatalf("description = %q; want %q", e.Description, want)
	}
}

func TestInvalidUTF8Description(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		return respond(400, "{\"ok\":false,\"error_code\":400,\"description\":\"a\xffb\"}"), nil
	}}
	_, err := newClient(t, rt).GetMe(t.Context())
	e, ok := errors.AsType[*telegram.Error](err)
	if !ok || !strings.HasPrefix(e.Description, "a") || !strings.HasSuffix(e.Description, "b") {
		t.Fatalf("err = %v", err)
	}
}

func TestResponseTooLarge(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		r := respond(200, "")
		r.ContentLength = -1
		r.Body = io.NopCloser(io.LimitReader(spaces{}, 16<<20+10))
		return r, nil
	}}
	_, err := newClient(t, rt).GetMe(t.Context())
	e, ok := errors.AsType[*telegram.Error](err)
	if !ok || !strings.Contains(e.Description, "larger") {
		t.Fatalf("err = %v", err)
	}
}

// spaces is an endless reader of spaces.
type spaces struct{}

func (spaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestTransportErrors(t *testing.T) {
	t.Parallel()
	timeout := &net.OpError{Op: "dial", Net: "tcp", Err: timeoutError{}}
	tests := []struct {
		name     string
		err      error
		is       error
		timeout  bool
		redacted bool
	}{
		{name: "refused", err: errors.New("connection refused")},
		{name: "with url", err: errors.New("dial https://api.example/bot" + fakeToken() + "/getMe failed"), redacted: true},
		{name: "with secret only", err: errors.New("weird " + fakeSecret()), redacted: true},
		{name: "net timeout", err: timeout, timeout: true},
		{name: "deadline with url", err: fmt.Errorf("%w at /bot%s", context.DeadlineExceeded, fakeToken()), is: context.DeadlineExceeded, timeout: true, redacted: true},
		{name: "canceled with url", err: fmt.Errorf("%w at /bot%s", context.Canceled, fakeToken()), is: context.Canceled, redacted: true},
		{name: "net timeout with url", err: fmt.Errorf("%w at /bot%s", timeout, fakeToken()), timeout: true, redacted: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) { return nil, tt.err }}
			_, err := newClient(t, rt).GetMe(t.Context())
			te, ok := errors.AsType[*telegram.TransportError](err)
			if !ok || te.Method != "getMe" {
				t.Fatalf("err = %T %v; want *TransportError", err, err)
			}
			for e := error(te); e != nil; e = errors.Unwrap(e) {
				assertNoSecret(t, e.Error())
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Fatalf("errors.Is(%v, %v) = false", err, tt.is)
			}
			if te.Timeout() != tt.timeout {
				t.Fatalf("Timeout() = %v, want %v", te.Timeout(), tt.timeout)
			}
			if got := strings.Contains(err.Error(), "[REDACTED]"); got != tt.redacted {
				t.Fatalf("redacted = %v in %q", got, err.Error())
			}
			if !tt.redacted && !errors.Is(err, tt.err) {
				t.Fatalf("cause not kept: %v", err)
			}
			if telegram.IsPermanent(err) {
				t.Fatal("transport errors must not be permanent")
			}
			if _, limited := telegram.RetryAfter(err); limited {
				t.Fatal("transport errors are not rate limits")
			}
		})
	}
}

// timeoutError is a net.Error that timed out.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestContextCanceled(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
	}))
	t.Cleanup(srv.Close)
	c, err := telegram.New(fakeToken(), telegram.WithBaseURL(srv.URL))
	must(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = c.GetMe(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want context.Canceled", err)
	}
	assertNoSecret(t, err.Error())
}

func TestRealServerRoundTrip(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bot"+fakeToken()+"/getMe" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":123456,"is_bot":true,"first_name":"Bot"}}`)
	}))
	c, err := telegram.New(fakeToken(), telegram.WithBaseURL(srv.URL+"/"))
	must(t, err)
	u, err := c.GetMe(t.Context())
	if err != nil || u.ID != c.BotID() {
		t.Fatalf("GetMe = %+v, %v", u, err)
	}
	srv.Close()
	_, err = c.GetMe(t.Context())
	if _, ok := errors.AsType[*telegram.TransportError](err); !ok {
		t.Fatalf("err = %T %v; want *TransportError", err, err)
	}
	assertNoSecret(t, err.Error())
}

func TestRedirectNotFollowed(t *testing.T) {
	t.Parallel()
	hit := make(chan string, 1)
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { hit <- r.URL.Path }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", other.URL+"/elsewhere")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	followed := 0
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { followed++; return nil }}
	c, err := telegram.New(fakeToken(), telegram.WithBaseURL(srv.URL), telegram.WithHTTPClient(hc))
	must(t, err)
	_, err = c.GetMe(t.Context())
	e, ok := errors.AsType[*telegram.Error](err)
	if !ok || e.Code != http.StatusTemporaryRedirect || !telegram.IsPermanent(err) {
		t.Fatalf("err = %v; want a permanent 307 *Error", err)
	}
	select {
	case p := <-hit:
		t.Fatalf("redirect followed to %q", p)
	default:
	}
	if followed != 0 {
		t.Fatal("the caller's client was used")
	}
}

func TestSetWebhookRedactsSecretToken(t *testing.T) {
	t.Parallel()
	secret := strings.Repeat("Zz9", 12)
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		return respond(400, `{"ok":false,"error_code":400,"description":"bad secret `+secret+`"}`), nil
	}}
	err := newClient(t, rt).SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://example.com/hook", SecretToken: secret})
	if err == nil {
		t.Fatal("want an error")
	}
	assertNoSecret(t, err.Error(), secret)
}

// TestRetryAfterSaturates checks that a retry_after too large for
// time.Duration saturates instead of overflowing into a negative wait.
func TestRetryAfterSaturates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		body   string
		header string
		want   time.Duration
	}{
		{name: "body huge", body: `{"ok":false,"error_code":429,"parameters":{"retry_after":10000000000}}`, want: math.MaxInt64},
		{name: "body beyond int64 seconds", body: `{"ok":false,"error_code":429,"parameters":{"retry_after":9223372037}}`, want: math.MaxInt64},
		{name: "body largest exact", body: `{"ok":false,"error_code":429,"parameters":{"retry_after":9223372036}}`, want: 9223372036 * time.Second},
		{name: "header huge", body: `{"ok":false,"error_code":429}`, header: "99999999999", want: math.MaxInt64},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
				r := respond(429, tt.body)
				if tt.header != "" {
					r.Header.Set("Retry-After", tt.header)
				}
				return r, nil
			}}
			_, err := newClient(t, rt).GetMe(t.Context())
			d, limited := telegram.RetryAfter(err)
			if !limited || d != tt.want {
				t.Fatalf("RetryAfter = %v, %v; want %v, true", d, limited, tt.want)
			}
		})
	}
}

func TestIsPermanentAndRetryAfterOnOtherErrors(t *testing.T) {
	t.Parallel()
	for _, err := range []error{nil, errors.New("x"), context.Canceled} {
		if telegram.IsPermanent(err) {
			t.Fatalf("IsPermanent(%v) = true", err)
		}
		if _, ok := telegram.RetryAfter(err); ok {
			t.Fatalf("RetryAfter(%v) ok", err)
		}
	}
	wrapped := fmt.Errorf("notify: %w", &telegram.Error{Method: "sendMessage", Code: 429, RetryAfter: time.Second})
	if d, ok := telegram.RetryAfter(wrapped); !ok || d != time.Second {
		t.Fatalf("RetryAfter(wrapped) = %v, %v", d, ok)
	}
	if !telegram.IsPermanent(fmt.Errorf("x: %w", telegram.ErrTooLarge)) {
		t.Fatal("ErrTooLarge must be permanent")
	}
}

// TestConfigErrorsArePermanent checks that the configuration errors of New
// are permanent, as the errors guide's table says: retrying cannot fix them.
func TestConfigErrorsArePermanent(t *testing.T) {
	t.Parallel()
	_, err := telegram.New("not-a-token")
	if !errors.Is(err, telegram.ErrInvalidToken) || !telegram.IsPermanent(err) {
		t.Fatalf("New(bad token) = %v; want permanent ErrInvalidToken", err)
	}
	_, err = telegram.New(fakeToken(), telegram.WithBaseURL("http://example.com"))
	if !errors.Is(err, telegram.ErrInvalidBaseURL) || !telegram.IsPermanent(err) {
		t.Fatalf("New(bad base URL) = %v; want permanent ErrInvalidBaseURL", err)
	}
}
