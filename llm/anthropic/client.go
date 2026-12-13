package anthropic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/redact"
)

// Defaults used when the matching option is not given.
const (
	// DefaultBaseURL is the Anthropic API origin.
	DefaultBaseURL = "https://api.anthropic.com"
	// DefaultVersion is the anthropic-version header value.
	DefaultVersion = "2023-06-01"
	// DefaultMaxTokens is the max_tokens sent when a request sets no
	// MaxOutputTokens, which the Messages API requires.
	DefaultMaxTokens = 8192
	// DefaultIdleTimeout is how long a stream may stay silent before it
	// fails with a timeout. Anthropic sends keep-alive pings, so a quiet
	// connection is a dead one.
	DefaultIdleTimeout = 5 * time.Minute
)

const (
	maxBodySize  = 64 << 20
	maxErrorBody = 1 << 20
)

// ErrInvalidOption is matched by errors.Is on the error every call of a
// [Client] returns when one of its options had an invalid value (an empty
// or unparsable base URL, a non-positive limit, a nil function).
var ErrInvalidOption = errors.New("anthropic: invalid option")

// Client is the Anthropic Messages adapter. It implements [core.Provider]
// and [core.ModelLister]. Create it with [New]; it is immutable afterwards
// and safe for concurrent use by multiple goroutines. Printing a Client
// never reveals the API key.
type Client struct {
	name      string
	baseURL   string
	version   string
	betas     []string
	headers   http.Header
	key       redact.Secret[string]
	keyFunc   func(context.Context) (string, error)
	maxTokens int
	hc        *http.Client
	log       *slog.Logger
	clk       clock.Clock
	idle      time.Duration
	maxEvent  int
	optErr    error
}

// Option configures a [Client]. Options apply in order; the last one for a
// setting wins.
type Option func(*Client)

// New returns a Client. Defaults: base URL [DefaultBaseURL], version
// [DefaultVersion], name "anthropic", max_tokens [DefaultMaxTokens], idle
// timeout [DefaultIdleTimeout], event size limit 16 MiB, the wall clock, a
// default [http.Client] that never follows redirects, and no logging. With
// no API key (and no key function) no credential header is sent, which
// suits gateways that authenticate otherwise.
//
// New does not fail: an invalid option is remembered and every method then
// returns an [*core.Error] of kind invalid_request wrapping
// [ErrInvalidOption].
func New(opts ...Option) *Client {
	c := &Client{
		name:      "anthropic",
		baseURL:   DefaultBaseURL,
		version:   DefaultVersion,
		maxTokens: DefaultMaxTokens,
		idle:      DefaultIdleTimeout,
		clk:       clock.System(),
		headers:   http.Header{},
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if c.hc == nil {
		c.hc = &http.Client{CheckRedirect: noRedirect}
	}
	return c
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (c *Client) invalidOption(format string, args ...any) {
	if c.optErr == nil {
		c.optErr = fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, args...))
	}
}

// WithAPIKey sets the API key sent as x-api-key. An empty key sends none.
// It replaces any earlier [WithKeyFunc].
func WithAPIKey(key string) Option {
	return func(c *Client) {
		c.key = redact.NewSecret(key)
		c.keyFunc = nil
	}
}

// WithKeyFunc sets a function called before every request to obtain the
// API key, for rotation or vault lookups. An error from it fails the call
// with an authentication error before anything is sent. A nil f is an
// invalid option.
func WithKeyFunc(f func(ctx context.Context) (string, error)) Option {
	return func(c *Client) {
		if f == nil {
			c.invalidOption("WithKeyFunc(nil)")
			return
		}
		c.keyFunc = f
	}
}

// WithBaseURL sets the API origin, for example "https://api.anthropic.com"
// or an Anthropic-compatible endpoint. Paths such as /v1/messages are
// appended to it. It must be an absolute http or https URL.
func WithBaseURL(u string) Option {
	return func(c *Client) {
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			c.invalidOption("WithBaseURL(%q): want an absolute http or https URL", redactURL(u))
			return
		}
		c.baseURL = strings.TrimRight(u, "/")
	}
}

// WithVersion sets the anthropic-version header. An empty value is an
// invalid option.
func WithVersion(v string) Option {
	return func(c *Client) {
		if v == "" {
			c.invalidOption("WithVersion(\"\")")
			return
		}
		c.version = v
	}
}

// WithBeta adds anthropic-beta feature flags, sent comma-joined on every
// request. Calls accumulate.
func WithBeta(flags ...string) Option {
	return func(c *Client) {
		for _, f := range flags {
			if f = strings.TrimSpace(f); f != "" {
				c.betas = append(c.betas, f)
			}
		}
	}
}

// WithHeader sets a static header on every request, for gateways that need
// one. It cannot override x-api-key, anthropic-version, anthropic-beta,
// content-type or accept.
func WithHeader(name, value string) Option {
	return func(c *Client) {
		if name == "" {
			c.invalidOption("WithHeader with an empty name")
			return
		}
		c.headers.Set(name, value)
	}
}

// WithName sets what [Client.Name] returns and what [core.Error.Provider]
// carries, for Anthropic-compatible endpoints (for example "deepseek").
// The default is "anthropic". An empty name is an invalid option.
func WithName(name string) Option {
	return func(c *Client) {
		if name == "" {
			c.invalidOption("WithName(\"\")")
			return
		}
		c.name = name
	}
}

// WithDefaultMaxTokens sets the max_tokens used when a request has no
// MaxOutputTokens. n must be positive. The default is [DefaultMaxTokens].
func WithDefaultMaxTokens(n int) Option {
	return func(c *Client) {
		if n <= 0 {
			c.invalidOption("WithDefaultMaxTokens(%d): want a positive number", n)
			return
		}
		c.maxTokens = n
	}
}

// WithHTTPClient sets the [http.Client] used for requests. A nil client is
// an invalid option. Redirects are never followed (a redirect would carry
// the API key to another host): when hc has no CheckRedirect, a copy of it
// with redirects disabled is used; set your own CheckRedirect to override
// that. Do not set a Timeout on it for streaming; use the request context.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc == nil {
			c.invalidOption("WithHTTPClient(nil)")
			return
		}
		cp := *hc
		if cp.CheckRedirect == nil {
			cp.CheckRedirect = noRedirect
		}
		c.hc = &cp
	}
}

// WithLogger sets the logger for debug messages about requests (method,
// path, status, never bodies or keys). The default is no logging. A nil
// logger is an invalid option.
func WithLogger(l *slog.Logger) Option {
	return func(c *Client) {
		if l == nil {
			c.invalidOption("WithLogger(nil)")
			return
		}
		c.log = l
	}
}

// WithClock sets the clock used to parse HTTP-date Retry-After values and
// to time the stream idle timeout. The default is the wall clock. A nil
// clock is an invalid option. Tests pass a fake clock from the clock
// module.
func WithClock(clk clock.Clock) Option {
	return func(c *Client) {
		if clk == nil {
			c.invalidOption("WithClock(nil)")
			return
		}
		c.clk = clk
	}
}

// WithIdleTimeout sets how long a stream may deliver no bytes, counting
// from the start of the request (so a server that never sends headers is
// covered too), before it
// fails with a timeout error (Executed set). Zero disables the timeout; a
// negative value is an invalid option. The default is
// [DefaultIdleTimeout].
func WithIdleTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d < 0 {
			c.invalidOption("WithIdleTimeout(%v): want zero or positive", d)
			return
		}
		c.idle = d
	}
}

// WithMaxEventSize bounds the size of one server-sent event, in bytes.
// n must be positive. The default is 16 MiB.
func WithMaxEventSize(n int) Option {
	return func(c *Client) {
		if n <= 0 {
			c.invalidOption("WithMaxEventSize(%d): want a positive number", n)
			return
		}
		c.maxEvent = n
	}
}

// Name returns the provider name: "anthropic" unless set with [WithName].
func (c *Client) Name() string { return c.name }

// String describes the client without its credentials.
func (c *Client) String() string {
	return fmt.Sprintf("anthropic.Client{name: %q, base_url: %q}", c.name, redactURL(c.baseURL))
}

// redactURL hides the password of a URL's userinfo, and the user name, so a
// base URL can be printed.
func redactURL(s string) string {
	p, err := url.Parse(s)
	if err != nil || p.User == nil {
		if err != nil && strings.Contains(s, "@") {
			return "(unparseable URL)"
		}
		return s
	}
	p.User = url.User("xxxxx")
	return p.String()
}

// GoString implements [fmt.GoStringer] without revealing credentials.
func (c *Client) GoString() string { return c.String() }

func (c *Client) debug(msg string, args ...any) {
	if c.log != nil {
		c.log.Debug(msg, args...)
	}
}

// apiKey returns the credential for one request.
func (c *Client) apiKey(ctx context.Context) (string, error) {
	if c.keyFunc != nil {
		k, err := c.keyFunc(ctx)
		if err != nil {
			return "", &core.Error{Kind: core.ErrorKindAuthentication, Provider: c.name, Message: "obtaining the API key failed", Err: err}
		}
		return k, nil
	}
	return c.key.Reveal(), nil
}

// ready reports a remembered option error or a done context before
// anything is sent.
func (c *Client) ready(ctx context.Context) error {
	if c.optErr != nil {
		return &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: c.name, Message: c.optErr.Error(), Err: c.optErr}
	}
	if err := ctx.Err(); err != nil {
		return c.ctxError(ctx, err, false)
	}
	return nil
}

// ctxError maps a context failure to a core error.
func (c *Client) ctxError(ctx context.Context, err error, executed bool) *core.Error {
	kind := core.ErrorKindCanceled
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		kind = core.ErrorKindTimeout
	}
	return &core.Error{Kind: kind, Provider: c.name, Executed: executed, Err: err}
}

// open sends one request and returns the open response for a 2xx status;
// any other status becomes a classified error. The caller closes the body.
// It returns the key used so callers can scrub with it.
func (c *Client) open(ctx context.Context, method, path string, body []byte, stream bool) (*http.Response, string, error) {
	if err := c.ready(ctx); err != nil {
		return nil, "", err
	}
	key, err := c.apiKey(ctx)
	if err != nil {
		return nil, "", err
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, key, &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: c.name, Message: core.Scrub(err.Error(), key)}
	}
	for k, vs := range c.headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("User-Agent", "go-x-llm-anthropic")
	req.Header.Set("anthropic-version", c.version)
	if len(c.betas) > 0 {
		req.Header.Set("anthropic-beta", strings.Join(c.betas, ","))
	}
	if key != "" {
		req.Header.Set("x-api-key", key)
	} else {
		req.Header.Del("x-api-key")
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	c.debug("anthropic request", "method", method, "path", path, "stream", stream)
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, key, c.transportError(ctx, err, key)
	}
	c.debug("anthropic response", "path", path, "status", resp.StatusCode)
	if resp.StatusCode/100 != 2 {
		defer func() { _ = resp.Body.Close() }()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return nil, key, c.statusError(resp, data, key)
	}
	return resp, key, nil
}
