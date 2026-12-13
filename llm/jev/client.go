package jev

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/core"
)

const (
	providerName = "jev"

	// DefaultBaseURL is the service's API root.
	DefaultBaseURL = "https://api.typesafe.ai"
	// DefaultModel is the model alias used when [WithModel] is not given.
	// Aliases move to new releases; pin a versioned name such as
	// "jev-1.14.0" for stable behavior and read [Result.Model].
	DefaultModel = "jev-latest"

	maxBody = 16 << 20
)

// secret holds the API key behind a pointer so that printing or logging a
// Client shows an address, never the key.
type secret struct{ v string }

// Client calls the Jev System One API. Create it with [New]. A Client is
// safe for concurrent use by multiple goroutines.
//
// A Client is deliberately not a [core.Provider]: Jev does not write text,
// it answers typed questions with probabilities, so it has its own small
// interface. It does reuse core's errors, usage and cost types.
type Client struct {
	key       *secret
	baseURL   string
	model     string
	hc        *http.Client
	timeout   time.Duration
	longCtx   bool
	log       *slog.Logger
	clk       clock.Clock
	policy    backoff.Policy
	attempts  int
	ambiguous bool
	userAgent string
}

// Option configures a [Client]; see [New].
type Option func(*Client) error

// WithBaseURL sets the API root, for a proxy or a test server such as
// [jevtest.Server]. The default is [DefaultBaseURL]. It must be an http or
// https URL.
func WithBaseURL(u string) Option {
	return func(c *Client) error {
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			return fmt.Errorf("%w: base URL %q", ErrInvalidOption, u)
		}
		c.baseURL = strings.TrimRight(u, "/")
		return nil
	}
}

// WithModel sets the model name or alias sent with every request. The
// default is [DefaultModel]. Use [Client.Models] to list what an account
// can use.
func WithModel(name string) Option {
	return func(c *Client) error {
		if name == "" {
			return fmt.Errorf("%w: empty model", ErrInvalidOption)
		}
		c.model = name
		return nil
	}
}

// WithHTTPClient sets the HTTP client. The default is a fresh client
// without its own timeout (see [WithTimeout]). A nil client is an error.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) error {
		if hc == nil {
			return fmt.Errorf("%w: nil HTTP client", ErrInvalidOption)
		}
		c.hc = hc
		return nil
	}
}

// WithTimeout bounds each attempt of a call, in addition to the caller's
// context. The default is 60 seconds; zero or less disables the bound.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) error { c.timeout = d; return nil }
}

// WithLongContext sends the header that raises the context limits of both
// the request and each question from 64k to 262k tokens, at the same price
// per token but slower and possibly less accurate. The default is off.
func WithLongContext(on bool) Option {
	return func(c *Client) error { c.longCtx = on; return nil }
}

// WithLogger sets the logger for retries (at debug level). The default is
// silence.
func WithLogger(l *slog.Logger) Option {
	return func(c *Client) error { c.log = l; return nil }
}

// WithClock sets the clock that times retry waits and Retry-After dates;
// tests pass a [clock.Fake]. The default is [clock.System]. A nil clock is
// an error.
func WithClock(clk clock.Clock) Option {
	return func(c *Client) error {
		if clk == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		c.clk = clk
		return nil
	}
}

// WithMaxAttempts sets how many times a call is tried at most, including
// the first; 1 turns retries off. The default is 3. Only failures that are
// safe to repeat are retried (see [WithRetryAmbiguous]). n must be at least
// 1.
func WithMaxAttempts(n int) Option {
	return func(c *Client) error {
		if n < 1 {
			return fmt.Errorf("%w: max attempts %d", ErrInvalidOption, n)
		}
		c.attempts = n
		return nil
	}
}

// WithBackoff sets the wait between retries. A wait the service asked for
// with Retry-After replaces it (capped at one minute). The default is half
// a second, doubling, capped at 30 seconds, with 50% jitter. An invalid
// policy is an error.
func WithBackoff(p backoff.Policy) Option {
	return func(c *Client) error {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidOption, err)
		}
		c.policy = p
		return nil
	}
}

// WithRetryAmbiguous also retries failures after which the service may
// already have processed the request: a connection lost after the request
// was sent, a gateway timeout, a malformed or oversized reply. Repeating them can bill
// the input tokens twice, so this is off by default.
func WithRetryAmbiguous(on bool) Option {
	return func(c *Client) error { c.ambiguous = on; return nil }
}

// New returns a Client that authenticates with apiKey, a key from the
// vendor's console. It sends no request. It returns [ErrInvalidOption],
// wrapped, for an empty key or an option with a bad value.
//
// The zero configuration talks to [DefaultBaseURL] with [DefaultModel],
// times each attempt out after 60 seconds and tries a call up to three
// times when that is safe.
func New(apiKey string, opts ...Option) (*Client, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("%w: empty API key", ErrInvalidOption)
	}
	c := &Client{
		key:       &secret{v: apiKey},
		baseURL:   DefaultBaseURL,
		model:     DefaultModel,
		hc:        &http.Client{},
		timeout:   60 * time.Second,
		clk:       clock.System(),
		policy:    backoff.Policy{Base: 500 * time.Millisecond, Max: 30 * time.Second, Factor: 2, Jitter: 0.5},
		attempts:  3,
		userAgent: "go-x-jev",
	}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

type wireRequest struct {
	Model     string                  `json:"model"`
	State     State                   `json:"state"`
	Questions map[string]wireQuestion `json:"questions"`
}

type wireResponse struct {
	Model   string                     `json:"model"`
	Answers map[string]json.RawMessage `json:"answers"`
	Usage   struct {
		In  *int64 `json:"input_tokens"`
		Out *int64 `json:"output_tokens"`
	} `json:"usage"`
}

// Decide asks questions about state in one request. The questions are
// answered independently and in parallel, so batching them costs about as
// much time as one; ask related, narrow questions together and combine the
// answers in code. A question that depends on another answer needs a second
// call.
//
// It returns [ErrInvalidState] or [ErrInvalidQuestion] (wrapped) before
// sending anything when the input is unusable. Service failures are
// [*core.Error] values with Provider "jev": errors.Is matches the core
// sentinels (core.ErrAuthentication for a bad key, core.ErrRateLimited and
// core.ErrOverloaded with RetryAfter, core.ErrContextLength for an overlong
// request, core.ErrInvalidRequest for a rejected one, core.ErrNetwork,
// core.ErrTimeout, core.ErrCanceled), and a rejected request carries a
// [*ValidationError] in its Err field. A malformed reply is core.ErrProtocol.
//
// Calls that fail safely (rate limited, overloaded, not connected) are
// retried; see [WithMaxAttempts] and [WithRetryAmbiguous].
func (c *Client) Decide(ctx context.Context, state State, questions ...Question) (*Result, error) {
	if err := state.validate(); err != nil {
		return nil, err
	}
	if len(questions) == 0 {
		return nil, questionErr("no questions")
	}
	wq := make(map[string]wireQuestion, len(questions))
	for _, q := range questions {
		if q == nil {
			return nil, questionErr("nil question")
		}
		name := q.Name()
		if name == "" {
			return nil, questionErr("empty question name")
		}
		if _, dup := wq[name]; dup {
			return nil, questionErr("duplicate question name %q", name)
		}
		w, err := q.wire()
		if err != nil {
			return nil, err
		}
		wq[name] = w
	}
	body, err := json.Marshal(wireRequest{Model: c.model, State: state, Questions: wq})
	if err != nil {
		return nil, fmt.Errorf("jev: encode request: %w", err)
	}
	var w wireResponse
	raw, err := c.do(ctx, http.MethodPost, "/v1/systemone", body, func(b []byte) error {
		w = wireResponse{}
		if err := json.Unmarshal(b, &w); err != nil || len(w.Answers) == 0 {
			why := "no answers"
			if err != nil {
				why = err.Error()
			}
			return &core.Error{Kind: core.ErrorKindProtocol, Provider: providerName, Message: "malformed reply: " + why, Executed: true, Err: err}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &Result{
		Model:   w.Model,
		Usage:   core.Usage{Input: w.Usage.In, Output: w.Usage.Out},
		Raw:     raw,
		answers: w.Answers,
	}, nil
}

// ModelInfo describes a model or alias an account can use.
type ModelInfo struct {
	// Name is the value for [WithModel].
	Name string `json:"name"`
	// Description is the vendor's description.
	Description string `json:"description"`
	// ReleaseDate is the release date as YYYY-MM-DD.
	ReleaseDate string `json:"release_date"`
}

// Models lists the models and aliases available to the client's key. It
// fails and retries like [Client.Decide].
func (c *Client) Models(ctx context.Context) ([]ModelInfo, error) {
	var w struct {
		Models []ModelInfo `json:"models"`
	}
	_, err := c.do(ctx, http.MethodGet, "/v1/models", nil, func(b []byte) error {
		w.Models = nil
		if err := json.Unmarshal(b, &w); err != nil {
			return &core.Error{Kind: core.ErrorKindProtocol, Provider: providerName, Message: "malformed reply: " + err.Error(), Executed: true, Err: err}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return w.Models, nil
}

// do sends one request with retries and returns the 2xx body. parse checks
// the body inside the retried attempt, so a reply that does not parse can
// be retried like any other ambiguous failure.
func (c *Client) do(ctx context.Context, method, path string, body []byte, parse func([]byte) error) ([]byte, error) {
	var out []byte
	opts := []backoff.Option{
		backoff.WithMaxAttempts(c.attempts),
		backoff.WithMaxRequestedDelay(time.Minute),
		backoff.WithAfter(c.clk.After),
		backoff.WithOnRetry(func(attempt int, err error, wait time.Duration) {
			if c.log != nil {
				c.log.LogAttrs(ctx, slog.LevelDebug, "jev: retrying", slog.Int("attempt", attempt), slog.Duration("wait", wait), slog.String("error", err.Error()))
			}
		}),
	}
	err := backoff.Retry(ctx, c.policy, func(ctx context.Context) error {
		b, err := c.once(ctx, method, path, body)
		if err == nil {
			err = parse(b)
		}
		if err != nil {
			if ce, ok := errors.AsType[*core.Error](err); ok {
				retry := ce.Retryable() || (c.ambiguous && ce.Executed && retryableKind(ce.Kind))
				switch {
				case !retry:
					return backoff.Permanent(err)
				case ce.RetryAfter > 0:
					return backoff.RetryAfter(err, ce.RetryAfter)
				}
			}
			return err
		}
		out = b
		return nil
	}, opts...)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
			// Retry stopped on the caller's context, before an attempt or
			// during a wait. Report it like a cancellation seen mid-call.
			if ce, ok := errors.AsType[*core.Error](err); !ok || (ce.Kind != core.ErrorKindCanceled && ce.Kind != core.ErrorKindTimeout) {
				w := &core.Error{Provider: providerName, Message: c.scrub(err.Error()), Err: err, Kind: core.ErrorKindCanceled}
				if errors.Is(ctxErr, context.DeadlineExceeded) {
					w.Kind = core.ErrorKindTimeout
				}
				if ok {
					w.Executed = ce.Executed
				}
				return nil, w
			}
		}
		// Whatever Retry gives up on still wraps the last *core.Error.
		return nil, err
	}
	return out, nil
}

func retryableKind(k core.ErrorKind) bool {
	switch k {
	case core.ErrorKindRateLimited, core.ErrorKindOverloaded, core.ErrorKindUpstream, core.ErrorKindProtocol, core.ErrorKindNetwork, core.ErrorKindTimeout:
		return true
	default:
		return false
	}
}

func (c *Client) once(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return nil, &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: providerName, Message: c.scrub(err.Error()), Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.key.v)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.longCtx {
		req.Header.Set("TypeSafe-Danger-Zone-Long-Context", "true")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, c.transportErr(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, c.transportErr(ctx, err)
	}
	if len(data) > maxBody {
		return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: providerName, Status: resp.StatusCode, Message: "reply too large", Executed: true}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return data, nil
	}
	return nil, c.statusErr(resp, data)
}

// transportErr classifies a failure before a complete reply arrived.
func (c *Client) transportErr(ctx context.Context, err error) error {
	ce := &core.Error{Provider: providerName, Message: c.scrub(err.Error()), Err: err, Executed: true}
	var op *net.OpError
	switch {
	case errors.Is(err, context.Canceled) && ctx.Err() != nil && !errors.Is(context.Cause(ctx), context.DeadlineExceeded):
		ce.Kind = core.ErrorKindCanceled
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		ce.Kind = core.ErrorKindTimeout
	default:
		ce.Kind = core.ErrorKindNetwork
		// A failed dial never sent the request, so repeating it is safe.
		ce.Executed = !errors.As(err, &op) || op.Op != "dial"
	}
	return ce
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// statusErr turns a non-2xx reply into a *core.Error.
func (c *Client) statusErr(resp *http.Response, data []byte) error {
	ce := &core.Error{
		Kind:     core.KindForStatus(resp.StatusCode),
		Provider: providerName,
		Status:   resp.StatusCode,
	}
	if ms, err := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("Retry-After-Ms")), 64); err == nil && ms > 0 && ms < 1e9 {
		ce.RetryAfter = time.Duration(ms * float64(time.Millisecond))
	} else if d, ok := core.ParseRetryAfter(resp.Header.Get("Retry-After"), c.clk.Now()); ok {
		ce.RetryAfter = d
	}
	issues := parseIssues(data)
	for i := range issues {
		issues[i].Loc, issues[i].Message = c.scrub(issues[i].Loc), c.scrub(issues[i].Message)
	}
	if len(issues) > 0 {
		ce.Type = issues[0].Type
		parts := make([]string, 0, len(issues))
		for _, i := range issues {
			s := i.Message
			if i.Loc != "" {
				s = i.Loc + ": " + s
			}
			parts = append(parts, s)
		}
		ce.Message = c.scrub(strings.Join(parts, "; "))
	} else {
		ce.Message = c.scrub(truncate(strings.TrimSpace(string(data)), 300))
	}
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		if resp.StatusCode == http.StatusBadRequest && maxTokens(issues) {
			ce.Kind = core.ErrorKindContextLength
			ce.Type = "max_tokens_exceeded"
		}
		if len(issues) > 0 {
			ce.Err = &ValidationError{Issues: issues}
		}
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		// A proxy gave up; the service may still be working on it.
		ce.Executed = true
	}
	return ce
}

// maxTokens reports whether a 400 body's detail is the vendor's
// max_tokens_exceeded error: its type or code, or a plain detail string.
// Echoed input in a validation item never counts.
func maxTokens(issues []Issue) bool {
	for _, i := range issues {
		if i.Type == "max_tokens_exceeded" || (i.Type == "" && i.Loc == "" && strings.Contains(i.Message, "max_tokens_exceeded")) {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (c *Client) scrub(s string) string { return core.Scrub(s, c.key.v) }

// parseIssues reads the "detail" of an error body: a string, an object with
// a message, or FastAPI-style validation items. It returns nil for a body
// it cannot read.
func parseIssues(data []byte) []Issue {
	var env struct {
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(data, &env) != nil || len(env.Detail) == 0 {
		return nil
	}
	var s string
	if json.Unmarshal(env.Detail, &s) == nil {
		return []Issue{{Message: s}}
	}
	var items []struct {
		Loc  []any  `json:"loc"`
		Msg  string `json:"msg"`
		Type string `json:"type"`
	}
	if json.Unmarshal(env.Detail, &items) == nil {
		out := make([]Issue, 0, len(items))
		for _, it := range items {
			parts := make([]string, len(it.Loc))
			for i, l := range it.Loc {
				parts[i] = fmt.Sprint(l)
			}
			out = append(out, Issue{Loc: strings.Join(parts, "."), Message: it.Msg, Type: it.Type})
		}
		return out
	}
	var obj struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(env.Detail, &obj) == nil {
		msg := cmp(obj.Message, obj.Error, string(env.Detail))
		return []Issue{{Message: msg, Type: cmp(obj.Type, obj.Code, "")}}
	}
	return nil
}

func cmp(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
