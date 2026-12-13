package gemini

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/sse"
)

const (
	// Family is the [core.Sealed.Family] of the opaque state this adapter
	// produces and accepts.
	Family = "gemini"
	// SealedThoughtSignature is the [core.Sealed.Type] of a Gemini thought
	// signature. A sealed part of this type follows the part it belongs to
	// and is attached to it again when the history is sent back.
	SealedThoughtSignature = "thought_signature"

	providerName       = "gemini"
	defaultBaseURL     = "https://generativelanguage.googleapis.com"
	defaultAPIVersion  = "v1beta"
	defaultIdleTimeout = 5 * time.Minute
	maxErrorBody       = 1 << 20
	maxResponseBody    = 64 << 20
	syntheticIDPrefix  = "gemini_call_"
)

// ErrInvalidOption is returned (wrapped) by [New] for an option with an
// invalid value.
var ErrInvalidOption = errors.New("gemini: invalid option")

// errIdle is the cancellation cause of a stream that went quiet.
var (
	errBadCredential = errors.New("gemini: the credential contains control characters")
	errIdle          = errors.New("gemini: stream idle timeout")
)

// errEmptyCredential is the cause of an authentication error when a
// credential function returns nothing.
var errEmptyCredential = errors.New("gemini: the credential function returned an empty credential")

// Client talks to the Gemini API over raw HTTP. It implements
// [core.Provider] and [core.ModelLister].
//
// A Client is immutable after [New] and safe for concurrent use by multiple
// goroutines. The zero Client works: it uses every default documented on
// the options and sends no credentials, which suits a proxy that adds its
// own.
//
// Printing a Client with fmt or logging it with slog shows a redaction
// marker, never the API key it holds.
type Client struct {
	baseURL    string
	apiVersion string
	apiKey     string
	keyFunc    func(context.Context) (string, error)
	tokenFunc  func(context.Context) (string, error)
	httpClient *http.Client
	logger     *slog.Logger
	now        func() time.Time
	maxEvent   int
	idle       time.Duration
	idleOff    bool
	err        error
}

var (
	_ core.Provider    = (*Client)(nil)
	_ core.ModelLister = (*Client)(nil)
)

// Option configures a [Client]. Options are applied in order; the last one
// of a kind wins.
type Option func(*Client)

func (c *Client) fail(format string, args ...any) {
	if c.err == nil {
		c.err = fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, args...))
	}
}

// New returns a Client configured by opts. It returns an error matching
// [ErrInvalidOption] when an option has an invalid value.
func New(opts ...Option) (*Client, error) {
	c := &Client{}
	for _, opt := range opts {
		opt(c)
	}
	if c.err != nil {
		return nil, c.err
	}
	return c, nil
}

// redacted is what fmt and slog show in place of a Client's state, so the
// API key never reaches a log line or an error message built with %v.
const redacted = "[REDACTED]"

// Format implements [fmt.Formatter] for every verb, so printing a Client
// with %v, %+v, %#v or %s shows the redaction marker. The key is held in
// an unexported field, which fmt does not hand to methods on its own type,
// so the redaction has to be on Client itself.
func (c *Client) Format(f fmt.State, verb rune) {
	_, _ = io.WriteString(f, redacted)
}

// GoString implements [fmt.GoStringer]; see [Client.Format].
func (c *Client) GoString() string {
	return redacted
}

// LogValue implements [slog.LogValuer], so a Client logged as an attribute
// shows the redaction marker in every handler; see [Client.Format].
func (c *Client) LogValue() slog.Value {
	return slog.StringValue(redacted)
}

func isVersionRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// WithAPIKey sets the API key, sent in the x-goog-api-key header. It is
// the simplest credential; there is no default. [WithKeyFunc] and
// [WithBearerTokenFunc] take precedence over it. New returns
// [ErrInvalidOption] for a key with control characters.
func WithAPIKey(key string) Option {
	return func(c *Client) {
		if hasControl(key) {
			c.fail("API key contains control characters")
			return
		}
		c.apiKey = key
	}
}

// WithKeyFunc sets a function that returns the API key for each request,
// for rotation or a vault. It is called once per HTTP call with that
// call's context; a failure fails the call with an authentication error.
// It takes precedence over [WithAPIKey]. New returns [ErrInvalidOption] for
// a nil function.
func WithKeyFunc(f func(ctx context.Context) (string, error)) Option {
	return func(c *Client) {
		if f == nil {
			c.fail("key function is nil")
			return
		}
		c.keyFunc = f
	}
}

// WithBearerTokenFunc sets a function that returns an OAuth 2.0 access
// token for each request, sent as "Authorization: Bearer"; no API key
// header is sent then. It is the hook for Google credentials (for example
// a token source from a Google auth library) without this module
// depending on one. It takes precedence over [WithAPIKey] and
// [WithKeyFunc]. New returns [ErrInvalidOption] for a nil function.
func WithBearerTokenFunc(f func(ctx context.Context) (string, error)) Option {
	return func(c *Client) {
		if f == nil {
			c.fail("bearer token function is nil")
			return
		}
		c.tokenFunc = f
	}
}

// WithBaseURL sets the API origin, without the version. The default is
// "https://generativelanguage.googleapis.com". A trailing slash is
// ignored. New returns [ErrInvalidOption] unless it is an http or https URL
// with a host.
func WithBaseURL(rawURL string) Option {
	return func(c *Client) {
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			c.fail("base URL %q is not an http(s) URL with a host", rawURL)
			return
		}
		c.baseURL = strings.TrimRight(rawURL, "/")
	}
}

// WithAPIVersion sets the API version path segment. The default is
// "v1beta". New returns [ErrInvalidOption] for an empty value or one with
// characters other than letters, digits, ".", "_" and "-".
func WithAPIVersion(version string) Option {
	return func(c *Client) {
		if version == "" || strings.ContainsFunc(version, func(r rune) bool { return !isVersionRune(r) }) {
			c.fail("API version %q is invalid", version)
			return
		}
		c.apiVersion = version
	}
}

// WithHTTPClient sets the HTTP client. The default is a client with the
// standard transport that does not follow redirects and has no overall
// timeout (streams can be long; use contexts for deadlines). A client you
// supply is used as is, except that a client without a CheckRedirect policy
// does not follow redirects either (the API key header would otherwise be
// forwarded to another host); set a CheckRedirect to opt in. New returns
// [ErrInvalidOption] for nil.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc == nil {
			c.fail("HTTP client is nil")
			return
		}
		c.httpClient = hc
	}
}

// WithLogger sets the logger for debug messages about requests. The
// default is no logging; credentials and message content are never logged.
func WithLogger(l *slog.Logger) Option {
	return func(c *Client) { c.logger = l }
}

// WithClock sets the source of "now", used to turn an HTTP-date Retry-After
// into a duration. The default is [time.Now]. New returns
// [ErrInvalidOption] for nil.
func WithClock(now func() time.Time) Option {
	return func(c *Client) {
		if now == nil {
			c.fail("clock is nil")
			return
		}
		c.now = now
	}
}

// WithMaxEventSize bounds the size of one server-sent event of a stream, in
// bytes. The default is 16 MiB. A larger event fails the stream with a
// protocol error. New returns [ErrInvalidOption] for a value below 1.
func WithMaxEventSize(n int) Option {
	return func(c *Client) {
		if n < 1 {
			c.fail("max event size %d is below 1", n)
			return
		}
		c.maxEvent = n
	}
}

// WithStreamIdleTimeout ends a stream that sends nothing for d with a
// timeout error. The default is five minutes; zero disables the check.
// New returns [ErrInvalidOption] for a negative value.
func WithStreamIdleTimeout(d time.Duration) Option {
	return func(c *Client) {
		switch {
		case d < 0:
			c.fail("stream idle timeout %v is negative", d)
		case d == 0:
			c.idleOff = true
		default:
			c.idle, c.idleOff = d, false
		}
	}
}

// Name returns "gemini". It implements [core.Provider].
func (c *Client) Name() string { return providerName }

func (c *Client) log() *slog.Logger {
	if c.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.logger
}

func (c *Client) clock() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}

func (c *Client) client() *http.Client {
	if c.httpClient != nil {
		if c.httpClient.CheckRedirect != nil {
			return c.httpClient
		}
		// Go forwards custom headers such as x-goog-api-key on a
		// cross-host redirect; never follow redirects unless the caller
		// set a policy.
		hc := *c.httpClient
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return &hc
	}
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (c *Client) idleTimeout() time.Duration {
	switch {
	case c.idleOff:
		return 0
	case c.idle > 0:
		return c.idle
	default:
		return defaultIdleTimeout
	}
}

func (c *Client) endpoint(path string) string {
	base, version := c.baseURL, c.apiVersion
	if base == "" {
		base = defaultBaseURL
	}
	if version == "" {
		version = defaultAPIVersion
	}
	return base + "/" + version + "/" + path
}

// modelPath returns the resource path of a model name: "gemini-2.5-pro",
// "models/gemini-2.5-pro" and "tunedModels/x" are accepted.
func modelPath(model string) string {
	for _, prefix := range []string{"models/", "tunedModels/"} {
		if rest, ok := strings.CutPrefix(model, prefix); ok {
			return prefix + url.PathEscape(rest)
		}
	}
	return "models/" + url.PathEscape(model)
}

// credentials returns the authentication header and the secrets to scrub
// from errors.
func (c *Client) credentials(ctx context.Context) (name, value string, secrets []string, err error) {
	switch {
	case c.tokenFunc != nil:
		tok, ferr := c.tokenFunc(ctx)
		if ferr == nil && hasControl(tok) {
			ferr = errBadCredential
		}
		if ferr != nil || tok == "" {
			return "", "", nil, c.credentialError(ctx, ferr)
		}
		return "Authorization", "Bearer " + tok, []string{tok}, nil
	case c.keyFunc != nil:
		key, ferr := c.keyFunc(ctx)
		if ferr == nil && hasControl(key) {
			ferr = errBadCredential
		}
		if ferr != nil || key == "" {
			return "", "", nil, c.credentialError(ctx, ferr)
		}
		return "x-goog-api-key", key, []string{key}, nil
	case c.apiKey != "":
		return "x-goog-api-key", c.apiKey, []string{c.apiKey}, nil
	}
	return "", "", nil, nil
}

func (c *Client) credentialError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return c.transportError(ctx, ctx.Err(), nil, false)
	}
	if err == nil {
		err = errEmptyCredential
	}
	return &core.Error{
		Kind: core.ErrorKindAuthentication, Provider: providerName,
		Message: "obtaining credentials failed", Err: err,
	}
}

// send performs one HTTP call and returns the response of a 2xx status. Any
// other status is turned into an error and the body is closed.
func (c *Client) send(ctx context.Context, method, rawURL string, body []byte, stream bool) (*http.Response, []string, error) {
	hname, hvalue, secrets, err := c.credentials(ctx)
	if err != nil {
		return nil, nil, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	hr, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, nil, &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: providerName, Message: "building the HTTP request failed", Err: err}
	}
	if body != nil {
		hr.Header.Set("Content-Type", "application/json")
	}
	if stream {
		hr.Header.Set("Accept", "text/event-stream")
	} else {
		hr.Header.Set("Accept", "application/json")
	}
	if hname != "" {
		hr.Header.Set(hname, hvalue)
	}
	resp, err := c.client().Do(hr)
	if err != nil {
		return nil, nil, c.transportError(ctx, err, secrets, false)
	}
	c.log().DebugContext(ctx, "gemini: response", "method", method, "status", resp.StatusCode)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer closeBody(resp)
		return nil, nil, c.httpError(resp, secrets)
	}
	return resp, secrets, nil
}

// Generate sends req to generateContent and returns the complete reply. It
// implements [core.Provider]. It returns an [*core.Error] (see its Kind) for
// provider failures, or a [*core.LossError] when req needs a feature the
// API cannot carry and [core.Request.AllowLosses] is not set.
func (c *Client) Generate(ctx context.Context, req *core.Request) (*core.Response, error) {
	body, losses, err := c.prepare(req)
	if err != nil {
		return nil, err
	}
	resp, secrets, err := c.send(ctx, http.MethodPost, c.endpoint(modelPath(req.Model)+":generateContent"), body, false)
	if err != nil {
		return nil, err
	}
	defer closeBody(resp)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		return nil, c.transportError(ctx, err, secrets, true)
	}
	if len(raw) > maxResponseBody {
		return nil, protocolError("response body is too large")
	}
	dec := c.newDecoder(req.Model, losses, secrets)
	events, err := dec.chunk(raw)
	if err != nil {
		return nil, err
	}
	tail, err := dec.finish()
	if err != nil {
		return nil, err
	}
	out, err := core.Collect(seqOf(append(events, tail...), nil))
	if err != nil {
		return nil, err
	}
	out.Raw = raw
	return out, nil
}

// Stream sends req to streamGenerateContent and yields the reply as
// events. It implements [core.Provider]. Failures before the first event
// are yielded first; stopping the iteration early cancels the request.
// Text is delivered as the API sends it; function calls arrive whole (the
// API does not stream their arguments), as a part start, one delta with
// the full arguments, and a part stop.
func (c *Client) Stream(ctx context.Context, req *core.Request) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		body, losses, err := c.prepare(req)
		if err != nil {
			yield(core.Event{}, err)
			return
		}
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		resp, secrets, err := c.send(ctx, http.MethodPost, c.endpoint(modelPath(req.Model)+":streamGenerateContent?alt=sse"), body, true)
		if err != nil {
			yield(core.Event{}, err)
			return
		}
		defer closeBody(resp)
		var rd io.Reader = resp.Body
		// The idle timer measures server silence only: it is stopped while
		// the consumer holds an event and restarted when it asks for more.
		emit := yield
		if d := c.idleTimeout(); d > 0 {
			timer := time.AfterFunc(d, func() { cancel(errIdle) })
			defer timer.Stop()
			rd = &idleReader{r: rd, timer: timer, d: d}
			emit = func(ev core.Event, err error) bool {
				timer.Stop()
				ok := yield(ev, err)
				if ok {
					timer.Reset(d)
				}
				return ok
			}
		}
		maxEvent := c.maxEvent
		dec := c.newDecoder(req.Model, losses, secrets)
		for sev, err := range sse.Events(rd, maxEvent) {
			if err != nil {
				emit(core.Event{}, c.streamReadError(ctx, err, secrets))
				return
			}
			events, derr := dec.chunk([]byte(sev.Data))
			for i := range events {
				if !emit(events[i], nil) {
					return
				}
			}
			if derr != nil {
				emit(core.Event{}, derr)
				return
			}
		}
		if ctx.Err() != nil && !dec.finished {
			emit(core.Event{}, c.transportError(ctx, ctx.Err(), secrets, true))
			return
		}
		events, err := dec.finish()
		for i := range events {
			if !emit(events[i], nil) {
				return
			}
		}
		if err != nil {
			emit(core.Event{}, err)
		}
	}
}

func closeBody(resp *http.Response) { _ = resp.Body.Close() }

func (c *Client) prepare(req *core.Request) ([]byte, []core.Loss, error) {
	if err := req.Validate(); err != nil {
		return nil, nil, err
	}
	body, losses, err := buildRequest(req)
	if err != nil {
		return nil, nil, err
	}
	if err := core.CheckLosses(losses, req.AllowLosses); err != nil {
		return nil, nil, err
	}
	return body, losses, nil
}

func (c *Client) streamReadError(ctx context.Context, err error, secrets []string) error {
	if errors.Is(err, sse.ErrEventTooLarge) {
		return &core.Error{Kind: core.ErrorKindProtocol, Provider: providerName, Executed: true, Message: "a stream event exceeds the size limit", Err: err}
	}
	return c.transportError(ctx, err, secrets, true)
}

// idleReader resets a timer whenever data arrives.
type idleReader struct {
	r     io.Reader
	timer *time.Timer
	d     time.Duration
}

func (i *idleReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.timer.Reset(i.d)
	}
	return n, err //nolint:wrapcheck // a transparent reader must not change the errors it passes on
}

func seqOf(events []core.Event, err error) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		for i := range events {
			if !yield(events[i], nil) {
				return
			}
		}
		if err != nil {
			yield(core.Event{}, err)
		}
	}
}
