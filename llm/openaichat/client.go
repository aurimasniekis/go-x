package openaichat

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

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/sse"
	"github.com/aurimasniekis/go-x/redact"
)

// ErrInvalidOption is returned by [New] when an option has an invalid
// value, or when the options leave no base URL.
var ErrInvalidOption = errors.New("openaichat: invalid option")

const (
	maxResponseBody = 64 << 20
	maxErrorBody    = 1 << 20
	maxMessageLen   = 2000
)

// Client talks to one OpenAI-compatible Chat Completions endpoint. It
// implements [core.Provider] and [core.ModelLister]. A Client is
// immutable after [New] and safe for concurrent use by multiple
// goroutines.
type Client struct {
	dialect  Dialect
	baseURL  string
	key      redact.Secret[string]
	keyFunc  func(context.Context) (string, error)
	headers  http.Header
	hc       *http.Client
	log      *slog.Logger
	now      func() time.Time
	maxEvent int
}

var (
	_ core.Provider    = (*Client)(nil)
	_ core.ModelLister = (*Client)(nil)
)

type config struct {
	dialect  Dialect
	baseURL  string
	key      string
	keyFunc  func(context.Context) (string, error)
	headers  http.Header
	hc       *http.Client
	log      *slog.Logger
	now      func() time.Time
	maxEvent int
	err      error
}

// Option configures a [Client]. See [New].
type Option func(*config)

// WithDialect sets the [Dialect]. The default is the zero Dialect, which
// needs [WithBaseURL]; use a preset such as [OpenAI] or [Ollama].
func WithDialect(d Dialect) Option { return func(c *config) { c.dialect = d } }

// WithBaseURL sets the base URL that "/chat/completions" and the model
// listing path are appended to, for example "https://api.openai.com/v1".
// It defaults to the dialect's BaseURL. [New] returns [ErrInvalidOption]
// for a URL that is not absolute http or https.
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = u } }

// WithAPIKey sets a fixed API key, sent as a bearer token. The key never
// appears in errors or logs.
func WithAPIKey(key string) Option { return func(c *config) { c.key = key } }

// WithKeyFunc sets a function that returns the API key for each call, for
// key rotation or vaults. It takes precedence over [WithAPIKey]; an error
// from it fails the call with a [core.ErrAuthentication] error before any
// network traffic. It must be safe for concurrent use.
func WithKeyFunc(f func(context.Context) (string, error)) Option {
	return func(c *config) { c.keyFunc = f }
}

// WithHeaders adds static headers to every request, for example
// OpenRouter's "HTTP-Referer" and "X-Title". Headers the adapter sets
// itself (Authorization, Content-Type, Accept) win over these. The map is
// copied.
func WithHeaders(h http.Header) Option { return func(c *config) { c.headers = h.Clone() } }

// WithHTTPClient sets the HTTP client. The default is a client without a
// timeout (streams may run long; bound calls with the context) that does
// not follow redirects. A client you supply is used as is.
func WithHTTPClient(hc *http.Client) Option { return func(c *config) { c.hc = hc } }

// WithLogger sets the logger for debug messages about requests: URL path,
// model and status, never keys or bodies. The default is silent.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.log = l } }

// WithClock sets the clock used to turn Retry-After dates and rate-limit
// reset durations into times. The default is [time.Now].
func WithClock(now func() time.Time) Option { return func(c *config) { c.now = now } }

// WithMaxEventSize bounds the size of one server-sent event in a stream.
// The default is 16 MiB ([sse.DefaultMaxEventSize]). [New] returns
// [ErrInvalidOption] for a value below 1.
func WithMaxEventSize(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.err = fmt.Errorf("%w: max event size %d is below 1", ErrInvalidOption, n)
			return
		}
		c.maxEvent = n
	}
}

// New returns a Client. Without options it has the zero [Dialect], so
// pass [WithDialect] or at least [WithBaseURL]. It returns an error that
// matches [ErrInvalidOption] for a missing or malformed base URL or an
// invalid option value.
func New(opts ...Option) (*Client, error) {
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.err != nil {
		return nil, cfg.err
	}
	base := cfg.baseURL
	if base == "" {
		base = cfg.dialect.BaseURL
	}
	if base == "" {
		return nil, fmt.Errorf("%w: no base URL (dialect %q has none; use WithBaseURL)", ErrInvalidOption, cfg.dialect.name())
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%w: base URL %q is not an absolute http or https URL", ErrInvalidOption, base)
	}
	c := &Client{
		dialect: cfg.dialect, baseURL: strings.TrimRight(base, "/"), key: redact.NewSecret(cfg.key), keyFunc: cfg.keyFunc,
		headers: cfg.headers, hc: cfg.hc, log: cfg.log, now: cfg.now, maxEvent: cfg.maxEvent,
	}
	if c.hc == nil {
		c.hc = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.maxEvent == 0 {
		c.maxEvent = sse.DefaultMaxEventSize
	}
	return c, nil
}

// String returns a description of the client that never includes the key.
func (c Client) String() string {
	return "openaichat.Client{" + c.dialect.name() + " " + c.baseURL + " key:" + c.redacted() + "}"
}

// GoString implements [fmt.GoStringer] without exposing the key.
func (c Client) GoString() string { return c.String() }

// Format implements [fmt.Formatter] so that no verb, %+v included,
// reflects into the key.
func (c Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue implements [slog.LogValuer]: a log record shows the dialect and
// base URL, never the key.
func (c Client) LogValue() slog.Value {
	return slog.GroupValue(slog.String("dialect", c.dialect.name()), slog.String("base_url", c.baseURL), slog.String("key", c.redacted()))
}

func (c Client) redacted() string {
	if c.key.Reveal() == "" && c.keyFunc == nil {
		return "none"
	}
	return "[redacted]"
}

// Name returns the dialect's name, "openaichat" for a dialect without one.
func (c *Client) Name() string { return c.dialect.name() }

// apiKey resolves the key for one call.
func (c *Client) apiKey(ctx context.Context) (string, error) {
	key := c.key.Reveal()
	if c.keyFunc != nil {
		k, err := c.keyFunc(ctx)
		if err != nil {
			return "", &core.Error{
				Kind: core.ErrorKindAuthentication, Provider: c.Name(),
				Message: "the key function failed", Err: err,
			}
		}
		key = k
	}
	if strings.ContainsFunc(key, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", &core.Error{
			Kind: core.ErrorKindAuthentication, Provider: c.Name(),
			Message: "the API key contains a control character",
		}
	}
	if key == "" && c.dialect.RequireKey {
		return "", &core.Error{
			Kind: core.ErrorKindAuthentication, Provider: c.Name(),
			Message: "no API key configured (use WithAPIKey or WithKeyFunc)",
		}
	}
	return key, nil
}

// roundTrip sends one request and returns the response when its status is
// 2xx. Any other outcome is a *core.Error and the body is closed.
func (c *Client) roundTrip(ctx context.Context, method, path string, body []byte, accept string) (*http.Response, string, error) {
	key, err := c.apiKey(ctx)
	if err != nil {
		return nil, "", err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return nil, key, &core.Error{
			Kind: core.ErrorKindInvalidRequest, Provider: c.Name(),
			Message: "building the HTTP request failed", Err: textError(core.Scrub(err.Error(), key)),
		}
	}
	for k, vs := range c.headers {
		req.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), vs...)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", accept)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, key, c.transportError(ctx, err, key)
	}
	if c.log != nil {
		c.log.LogAttrs(ctx, slog.LevelDebug, "openaichat response",
			slog.String("provider", c.Name()), slog.String("path", path), slog.Int("status", resp.StatusCode))
	}
	if resp.StatusCode/100 != 2 {
		defer closeBody(resp)
		return nil, key, c.statusError(resp, key)
	}
	return resp, key, nil
}

// textError is an error that is only a message, for errors rebuilt after
// scrubbing.
type textError string

func (e textError) Error() string { return string(e) }

// closeBody closes a response body whose close error carries no information.
func closeBody(resp *http.Response) { _ = resp.Body.Close() }

func slogModel(m string) slog.Attr { return slog.String("model", m) }

func (c *Client) debug(ctx context.Context, msg string, attrs ...slog.Attr) {
	if c.log != nil {
		c.log.LogAttrs(ctx, slog.LevelDebug, msg, attrs...)
	}
}
