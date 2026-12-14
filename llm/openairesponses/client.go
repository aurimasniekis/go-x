package openairesponses

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/sse"
	"github.com/aurimasniekis/go-x/redact"
)

// DefaultBaseURL is the base URL used when [WithBaseURL] is not given.
const DefaultBaseURL = "https://api.openai.com/v1"

// Family is the [core.Sealed.Family] of the opaque state this adapter
// produces (encrypted reasoning items and hosted-tool items). Sealed parts
// of any other family are dropped when a request is built.
const Family = "openai-responses"

// DefaultName is the [core.Provider.Name] used when [WithName] is not
// given.
const DefaultName = "openai"

// maxResponseBytes bounds a non-streaming reply body.
const maxResponseBytes = 64 << 20

// maxErrorBytes bounds an error body kept for the message.
const maxErrorBytes = 1 << 20

// ErrInvalidOption is wrapped by the error every call returns when an
// option given to [New] was invalid (for example a base URL that is not an
// absolute http or https URL). Test with errors.Is.
var ErrInvalidOption = errors.New("openairesponses: invalid option")

// Client is a [core.Provider] and [core.ModelLister] for the OpenAI
// Responses API (POST /responses, GET /models) and compatible servers.
//
// Create it with [New]; the zero Client is not usable. A Client is
// immutable after New and safe for concurrent use by multiple goroutines.
// It does no retries: wrap it with a router or retry middleware.
type Client struct {
	name      string
	baseURL   string
	key       redact.Secret[string]
	keyFunc   func(context.Context) (string, error)
	hc        *http.Client
	logger    *slog.Logger
	now       func() time.Time
	headers   http.Header
	stateless bool
	maxEvent  int
	optErr    error
}

// Option configures a [Client].
type Option func(*Client)

// New returns a Client. Defaults: base URL [DefaultBaseURL], provider name
// [DefaultName], no credentials (no Authorization header is sent), an
// *http.Client with no overall timeout that does not follow redirects,
// stateless mode on, 16 MiB maximum size of one stream event, the system
// clock, and no logging.
//
// New never fails; an invalid option is reported by every later call as an
// error matching [ErrInvalidOption].
func New(opts ...Option) *Client {
	c := &Client{
		name:      DefaultName,
		baseURL:   DefaultBaseURL,
		stateless: true,
		now:       time.Now,
		headers:   http.Header{},
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if c.hc == nil {
		c.hc = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return c
}

func (c *Client) invalid(format string, args ...any) {
	if c.optErr == nil {
		c.optErr = fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, args...))
	}
}

// WithAPIKey sets a fixed API key, sent as a Bearer token. An empty key is
// an invalid option.
func WithAPIKey(key string) Option {
	return func(c *Client) {
		if key == "" {
			c.invalid("WithAPIKey: empty key")
			return
		}
		c.key = redact.NewSecret(key)
	}
}

// WithKeyFunc sets a function that returns the API key for each request,
// for rotation or vaults. It takes precedence over [WithAPIKey]. A failure
// becomes an authentication [core.Error] wrapping the function's error,
// and the request is not sent. A nil function is an invalid option.
func WithKeyFunc(f func(ctx context.Context) (string, error)) Option {
	return func(c *Client) {
		if f == nil {
			c.invalid("WithKeyFunc: nil function")
			return
		}
		c.keyFunc = f
	}
}

// WithBaseURL sets the API base URL, a trailing slash is trimmed, for
// example "http://localhost:8000/v1" for a local server. It must be an
// absolute http or https URL.
func WithBaseURL(u string) Option {
	return func(c *Client) {
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			c.invalid("WithBaseURL: %q is not an absolute http or https URL", u)
			return
		}
		c.baseURL = strings.TrimRight(u, "/")
	}
}

// WithHTTPClient sets the HTTP client. A client with an overall Timeout
// also bounds streams; prefer a context deadline. The default client
// refuses redirects; a client you supply follows them as net/http does
// (the Authorization header is dropped only on cross-host redirects). A nil
// client is an invalid option.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc == nil {
			c.invalid("WithHTTPClient: nil client")
			return
		}
		c.hc = hc
	}
}

// WithLogger sets the logger for debug records of requests and replies.
// Keys and prompts are never logged. Without a logger the client is silent.
func WithLogger(l *slog.Logger) Option {
	return func(c *Client) { c.logger = l }
}

// WithClock sets the source of "now", used to turn rate-limit reset
// durations and HTTP-date Retry-After values into times. The default is
// [time.Now]. A nil function is an invalid option.
func WithClock(now func() time.Time) Option {
	return func(c *Client) {
		if now == nil {
			c.invalid("WithClock: nil function")
			return
		}
		c.now = now
	}
}

// WithHeaders adds static headers to every request, for example
// "OpenAI-Organization" or gateway headers. Authorization and
// Content-Type cannot be overridden and are ignored here.
func WithHeaders(h http.Header) Option {
	return func(c *Client) {
		for k, vs := range h {
			if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Content-Type") {
				continue
			}
			for _, v := range vs {
				c.headers.Add(k, v)
			}
		}
	}
}

// WithName sets [Client.Name], which appears in [core.Error.Provider], for
// example "codex" or "my-gateway". The default is [DefaultName]. An empty
// name is an invalid option.
func WithName(name string) Option {
	return func(c *Client) {
		if name == "" {
			c.invalid("WithName: empty name")
			return
		}
		c.name = name
	}
}

// WithStateless turns stateless mode on (the default) or off.
//
// Stateless mode sends "store": false, asks for encrypted reasoning
// content whenever the request configures reasoning, and replays reasoning
// items from the history you send, so the server keeps nothing and a
// conversation can move between processes. Reasoning items that carry no
// encrypted content cannot be replayed statelessly and are dropped with a
// [core.SeverityDrop] loss. With stateless mode off, "store" is left to
// the server (on) and reasoning items are replayed as received; use
// [core.Request.Extra] "previous_response_id" to continue a stored
// response.
func WithStateless(on bool) Option {
	return func(c *Client) { c.stateless = on }
}

// WithMaxEventSize sets the largest accepted stream event in bytes; a
// larger one fails the stream with a protocol error. The default is 16 MiB.
// A value below one is an invalid option.
func WithMaxEventSize(n int) Option {
	return func(c *Client) {
		if n < 1 {
			c.invalid("WithMaxEventSize: %d is not positive", n)
			return
		}
		c.maxEvent = n
	}
}

// Name returns the provider name: [DefaultName] or the value of
// [WithName].
func (c *Client) Name() string { return c.name }

// Generate sends req as a non-streaming request and returns the complete
// reply. The reply's Raw field holds the response body.
//
// It returns an [*core.Error] (kind invalid_request for a bad [core.Request]
// or a bad option, authentication for a key failure, and the kinds of
// [core.KindForStatus] refined by the API's error code), or a
// [*core.LossError] when the request needs a feature the API cannot carry
// and AllowLosses is not set. A response with status "failed" is returned
// as an [*core.Error] with Executed set.
func (c *Client) Generate(ctx context.Context, req *core.Request) (*core.Response, error) {
	body, losses, err := c.prepare(req, false)
	if err != nil {
		return nil, err
	}
	resp, key, err := c.send(ctx, http.MethodPost, "/responses", body, "application/json")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, c.transportError(ctx, key, err, true)
	}
	out, err := c.parseResponse(key, data)
	if err != nil {
		return nil, err
	}
	out.Losses = append(out.Losses, losses...)
	out.RateLimits = parseRateLimits(resp.Header, c.now())
	return out, nil
}

// Stream sends req as a streaming request and yields the reply as events
// in the order documented by [core.EventKind].
//
// Errors found before the first event (a bad request, an HTTP error) are
// the first and only item. A failure later (a "response.failed" or
// "error" event, a broken connection, a stream that ends without a final
// event) is the last item, with Executed set. Unknown stream events are
// yielded as [core.EventUnknown] with Raw set. Stopping the iteration early
// closes the connection.
func (c *Client) Stream(ctx context.Context, req *core.Request) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		body, losses, err := c.prepare(req, true)
		if err != nil {
			yield(core.Event{}, err)
			return
		}
		resp, key, err := c.send(ctx, http.MethodPost, "/responses", body, "text/event-stream")
		if err != nil {
			yield(core.Event{}, err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		tr := newTranslator(c, key, losses, parseRateLimits(resp.Header, c.now()))
		rd := sse.NewReader(resp.Body, c.maxEvent)
		for {
			if ctx.Err() != nil {
				yield(core.Event{}, c.transportError(ctx, key, ctx.Err(), true))
				return
			}
			ev, err := rd.Next()
			if err != nil {
				if errors.Is(err, io.EOF) {
					yield(core.Event{}, &core.Error{
						Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true,
						Message: "stream ended without a completed, incomplete or failed event",
					})
					return
				}
				if errors.Is(err, sse.ErrEventTooLarge) {
					yield(core.Event{}, &core.Error{
						Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true,
						Message: "stream event too large", Err: err,
					})
					return
				}
				yield(core.Event{}, c.transportError(ctx, key, err, true))
				return
			}
			if strings.TrimSpace(ev.Data) == "[DONE]" {
				continue
			}
			events, done, terr := tr.feed([]byte(ev.Data))
			for i := range events {
				if !yield(events[i], nil) {
					return
				}
			}
			if terr != nil {
				yield(core.Event{}, terr)
				return
			}
			if done {
				return
			}
		}
	}
}

// Models lists the models the server offers (GET /models). Only the IDs are
// reported: the endpoint states no capabilities, limits or prices, so those
// stay unknown. Errors are as for [Client.Generate].
func (c *Client) Models(ctx context.Context) ([]core.ModelInfo, error) {
	if c.optErr != nil {
		return nil, c.optionError()
	}
	resp, key, err := c.send(ctx, http.MethodGet, "/models", nil, "application/json")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, c.transportError(ctx, key, err, true)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true, Message: "invalid model list", Err: err}
	}
	out := make([]core.ModelInfo, 0, len(list.Data))
	for _, m := range list.Data {
		out = append(out, core.ModelInfo{ID: m.ID})
	}
	return out, nil
}

func (c *Client) optionError() error {
	return &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: c.name, Err: c.optErr}
}

// prepare validates req and builds the request body.
func (c *Client) prepare(req *core.Request, stream bool) ([]byte, []core.Loss, error) {
	if c.optErr != nil {
		return nil, nil, c.optionError()
	}
	if err := req.Validate(); err != nil {
		if ce, ok := errors.AsType[*core.Error](err); ok {
			ce.Provider = c.name
		}
		return nil, nil, err
	}
	body, losses, err := c.buildBody(req, stream)
	if err != nil {
		return nil, nil, err
	}
	if err := core.CheckLosses(losses, req.AllowLosses); err != nil {
		return nil, nil, err
	}
	return body, losses, nil
}

// send performs the HTTP call. A non-2xx answer is turned into an error
// and its body closed; on success the caller closes the body. The returned
// key is the credential used, for scrubbing.
func (c *Client) send(ctx context.Context, method, path string, body []byte, accept string) (*http.Response, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", c.transportError(ctx, "", err, false)
	}
	key := c.key.Reveal()
	if c.keyFunc != nil {
		k, err := c.keyFunc(ctx)
		if err != nil {
			return nil, "", &core.Error{
				Kind: core.ErrorKindAuthentication, Provider: c.name,
				Message: "key function failed", Err: fmt.Errorf("key function: %w", err),
			}
		}
		key = k
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return nil, key, &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: c.name, Message: core.Scrub(err.Error(), key)}
	}
	for k, vs := range c.headers {
		for _, v := range vs {
			httpReq.Header.Add(k, v)
		}
	}
	httpReq.Header.Set("Accept", accept)
	if body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	if c.logger != nil {
		c.logger.LogAttrs(ctx, slog.LevelDebug, "openairesponses: request", slog.String("provider", c.name), slog.String("method", method), slog.String("path", path))
	}
	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return nil, key, c.transportError(ctx, key, err, !isDialError(err))
	}
	if c.logger != nil {
		c.logger.LogAttrs(ctx, slog.LevelDebug, "openairesponses: reply", slog.String("provider", c.name), slog.Int("status", resp.StatusCode))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, key, nil
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	return nil, key, c.httpError(key, resp.StatusCode, resp.Header, data)
}

// isDialError reports whether err means the connection was never made, so
// the request cannot have been processed.
func isDialError(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
}

// transportError classifies a failure of the connection or of reading the
// body. executed says whether the server may have processed the request.
func (c *Client) transportError(ctx context.Context, key string, err error, executed bool) *core.Error {
	kind := core.ErrorKindNetwork
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		kind = core.ErrorKindCanceled
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) ||
		(errors.As(err, &ne) && ne.Timeout()):
		kind = core.ErrorKindTimeout
	}
	return &core.Error{
		Kind: kind, Provider: c.name, Executed: executed,
		Err: scrubbed{err: err, key: redact.NewSecret(key)},
	}
}

// scrubbed wraps an error so its text never contains the key while
// errors.Is and errors.As still see the original.
type scrubbed struct {
	err error
	key redact.Secret[string]
}

func (s scrubbed) Error() string { return core.Scrub(s.err.Error(), s.key.Reveal()) }
func (s scrubbed) Unwrap() error { return s.err }
