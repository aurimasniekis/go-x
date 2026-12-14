package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DefaultBaseURL is the public Bot API endpoint. New uses it unless
// WithBaseURL names another one, such as a self-hosted Bot API server.
const DefaultBaseURL = "https://api.telegram.org"

// MaxDownloadSize is the default limit of Client.Download: 20 MiB, the
// largest file the public Bot API hands out through getFile.
const MaxDownloadSize = 20 << 20

const (
	// maxResponseSize bounds one JSON answer; 100 updates with long
	// texts fit many times over.
	maxResponseSize = 16 << 20
	// maxDescription bounds the server text kept in an *Error, marker
	// included.
	maxDescription = 256
	// redacted replaces the token and other secrets in error text.
	redacted = "[REDACTED]"
)

// Option configures a Client in New.
type Option func(*config)

type config struct {
	baseURL     string
	hc          *http.Client
	logger      *slog.Logger
	maxDownload int64
}

// WithBaseURL sets the Bot API endpoint (default DefaultBaseURL), for a
// self-hosted Bot API server or a test server. It must be an absolute
// https URL without credentials, query or fragment; plain http is accepted
// only for a loopback host (localhost, 127.0.0.0/8, ::1). A trailing slash
// is ignored. New returns ErrInvalidBaseURL for anything else.
func WithBaseURL(baseURL string) Option {
	return func(c *config) { c.baseURL = baseURL }
}

// WithHTTPClient sets the HTTP client that sends requests (default: a
// client with no timeout of its own, so every call is bounded only by its
// context). New copies the client and disables redirects on the copy: a
// redirect could carry the token to another host. A client Timeout shorter
// than a GetUpdates long-poll timeout makes every poll fail.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *config) { c.hc = hc }
}

// WithLogger sets a logger that receives one debug record per request with
// the method name, HTTP status and duration, never the token or the
// parameters (default: no logging).
func WithLogger(logger *slog.Logger) Option {
	return func(c *config) { c.logger = logger }
}

// WithMaxDownloadSize sets the largest file Client.Download copies
// (default MaxDownloadSize). Raise it for a self-hosted Bot API server,
// which serves larger files. Values of zero or less keep the default.
func WithMaxDownloadSize(n int64) Option {
	return func(c *config) {
		if n > 0 {
			c.maxDownload = n
		}
	}
}

// Client calls the Telegram Bot API with one bot token.
//
// The token appears only in request URLs. Errors returned by a Client
// never contain it, and redirects are never followed. Errors also omit the
// token's secret part (the text after the colon) and the webhook secret
// token, URL path and query passed to SetWebhook, but only when that part is
// at least 4 bytes long: shorter ones would mangle unrelated text, so they
// are left in place. The token is held behind a pointer, so no fmt verb,
// including the bad-verb %p, prints it.
//
// A Client is immutable after New and safe for concurrent use. The zero
// value is not usable; create one with New.
type Client struct {
	base        string      // scheme://host[/path], no trailing slash
	cred        *credential // the token lives behind a pointer: fmt never follows it
	botID       int64
	hc          *http.Client
	logger      *slog.Logger
	maxDownload int64
}

// New returns a Client for the bot token, which must have the shape
// BotFather hands out: a numeric bot ID, a colon and the secret
// ("123456:ABC-DEF..."). It returns ErrInvalidToken for a malformed token
// and ErrInvalidBaseURL for a base URL WithBaseURL does not accept. Neither
// error contains the token.
func New(token string, opts ...Option) (*Client, error) {
	botID, ok := parseToken(token)
	if !ok {
		return nil, ErrInvalidToken
	}
	cfg := config{baseURL: DefaultBaseURL, maxDownload: MaxDownloadSize}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	base, err := parseBaseURL(cfg.baseURL)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{}
	if cfg.hc != nil {
		c := *cfg.hc
		hc = &c
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{
		base:        base,
		cred:        &credential{token: token},
		botID:       botID,
		hc:          hc,
		logger:      cfg.logger,
		maxDownload: cfg.maxDownload,
	}, nil
}

// credential holds the bot token apart from the Client value, so formatting
// a Client (or a struct that embeds one) with a verb that bypasses Format,
// such as %p, cannot reach it.
type credential struct{ token string }

// minSecretLen is the shortest secret that error redaction replaces on its
// own; shorter ones would mangle unrelated text.
const minSecretLen = 4

// Format implements fmt.Formatter for every verb (%v, %+v, %#v, %s, ...).
// It prints only the base URL and the bot ID, never the token.
func (c Client) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "telegram.Client{BaseURL: %q, BotID: %d}", c.base, c.botID)
}

// LogValue implements slog.LogValuer. It logs only the base URL and the bot
// ID, never the token.
func (c *Client) LogValue() slog.Value {
	if c == nil {
		return slog.StringValue("<nil>")
	}
	return slog.GroupValue(slog.String("base_url", c.base), slog.Int64("bot_id", c.botID))
}

// BotID returns the bot's user ID, the numeric part of the token before
// the colon. It is public information, not a secret.
func (c *Client) BotID() int64 { return c.botID }

// Call invokes a Bot API method that has no typed method here. params is
// encoded as the JSON request body (nil sends none) and the answer's
// result is decoded into result (nil ignores it). method must be a plain
// method name such as "getChat"; anything else returns ErrInvalidRequest.
// Errors are those described in the package documentation; Call cannot
// redact secrets carried in params from server answers.
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	if !validMethod(method) {
		return fmt.Errorf("telegram: %w: invalid method name", ErrInvalidRequest)
	}
	return c.call(ctx, method, params, result)
}

// call sends one method call and decodes Telegram's answer envelope.
// secrets are redacted from errors in addition to the token.
func (c *Client) call(ctx context.Context, method string, params, result any, secrets ...string) error {
	var body io.Reader = http.NoBody
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("telegram: %s: encode parameters: %w", method, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/bot"+c.cred.token+"/"+method, body)
	if err != nil {
		return c.transportError(method, err, secrets...)
	}
	if params != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.roundTrip(ctx, method, req, result, secrets...)
}

// roundTrip sends req and decodes Telegram's answer envelope into result.
func (c *Client) roundTrip(ctx context.Context, method string, req *http.Request, result any, secrets ...string) error {
	resp, err := c.send(ctx, method, req, secrets...)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return c.transportError(method, err, secrets...)
	}
	if len(raw) > maxResponseSize {
		return &Error{Method: method, Code: resp.StatusCode, Description: "response is larger than 16 MiB"}
	}
	return c.decode(method, resp.StatusCode, resp.Header.Get("Retry-After"), raw, result, secrets)
}

// send performs req and logs the outcome.
func (c *Client) send(ctx context.Context, method string, req *http.Request, secrets ...string) (*http.Response, error) {
	start := time.Now()
	resp, err := c.hc.Do(req)
	status := 0
	if err == nil {
		status = resp.StatusCode
	}
	if c.logger != nil {
		c.logger.LogAttrs(ctx, slog.LevelDebug, "telegram request",
			slog.String("method", method),
			slog.Int("status", status),
			slog.Duration("duration", time.Since(start)),
		)
	}
	if err != nil {
		// When the context ends mid-upload, the transport may close the
		// request body first and report that (io.ErrClosedPipe) instead.
		if cerr := ctx.Err(); cerr != nil && !errors.Is(err, cerr) {
			err = cerr
		}
		return nil, c.transportError(method, err, secrets...)
	}
	return resp, nil
}

// envelope is the shape of every Bot API answer.
type envelope struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  *struct {
		RetryAfter      int64 `json:"retry_after"`
		MigrateToChatID int64 `json:"migrate_to_chat_id"`
	} `json:"parameters"`
}

// decode turns a raw answer into result or an *Error.
func (c *Client) decode(method string, status int, retryAfter string, raw []byte, result any, secrets []string) error {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		// Not Telegram's envelope (a proxy's error page, say): report the
		// status, never the body.
		return &Error{Method: method, Code: status, Description: "response is not a Bot API answer"}
	}
	if !env.OK {
		e := &Error{Method: method, Code: env.ErrorCode, Description: c.clean(env.Description, secrets)}
		if e.Code == 0 {
			e.Code = status
		}
		if env.Parameters != nil {
			if env.Parameters.RetryAfter > 0 {
				e.RetryAfter = secondsDuration(env.Parameters.RetryAfter)
			}
			e.MigrateToChatID = env.Parameters.MigrateToChatID
		}
		if e.RetryAfter == 0 && e.Code == http.StatusTooManyRequests {
			if n, err := strconv.ParseInt(strings.TrimSpace(retryAfter), 10, 64); err == nil && n > 0 {
				e.RetryAfter = secondsDuration(n)
			}
		}
		return e
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(env.Result, result); err != nil {
		return &Error{Method: method, Code: status, Description: c.clean("cannot decode result: "+err.Error(), secrets)}
	}
	return nil
}

// transportError turns a failure below the Bot API into a *TransportError
// whose text holds no URL and no secret: the token, its secret part and
// the secrets given (the webhook secret token, say) are redacted.
func (c *Client) transportError(method string, err error, secrets ...string) error {
	if ue, ok := err.(*url.Error); ok { //nolint:errorlint // only the outermost *url.Error carries the URL
		err = ue.Err
	}
	msg := err.Error()
	if clean := c.clean(msg, secrets); clean != msg {
		re := &redactedError{msg: clean, timeout: isTimeout(err)}
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			re.ctxErr = context.DeadlineExceeded
		case errors.Is(err, context.Canceled):
			re.ctxErr = context.Canceled
		}
		err = re
	}
	return &TransportError{Method: method, Err: err}
}

// clean removes the token, its secret part and secrets from s, replaces
// control characters and invalid UTF-8, and bounds the length.
func (c *Client) clean(s string, secrets []string) string {
	s = strings.ReplaceAll(s, c.cred.token, redacted)
	// A very short secret half would also match unrelated text, so only
	// secrets of minSecretLen or more are redacted on their own.
	if _, secret, ok := strings.Cut(c.cred.token, ":"); ok && len(secret) >= minSecretLen {
		s = strings.ReplaceAll(s, secret, redacted)
	}
	for _, secret := range secrets {
		if len(secret) >= minSecretLen {
			s = strings.ReplaceAll(s, secret, redacted)
		}
	}
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > maxDescription {
		const marker = "..."
		cut := maxDescription - len(marker)
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + marker
	}
	return s
}

// secondsDuration converts whole seconds from Telegram into a duration. A
// value too large for time.Duration saturates at the largest duration
// instead of overflowing into a negative one.
func secondsDuration(n int64) time.Duration {
	const maxSeconds = int64(math.MaxInt64 / time.Second)
	if n > maxSeconds {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(n) * time.Second
}

// parseToken checks the token shape "<digits>:<[A-Za-z0-9_-]+>" and
// returns the bot ID. The shape keeps a token from adding path segments,
// a query or a fragment to request URLs.
func parseToken(token string) (int64, bool) {
	id, secret, ok := strings.Cut(token, ":")
	if !ok || id == "" || len(id) > 20 || secret == "" || len(secret) > 128 {
		return 0, false
	}
	for i := range len(id) {
		if id[i] < '0' || id[i] > '9' {
			return 0, false
		}
	}
	for i := range len(secret) {
		if !isTokenChar(secret[i]) {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// isTokenChar reports whether b may appear in a token secret or a webhook
// secret token: A-Z, a-z, 0-9, _ and -.
func isTokenChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
}

// validMethod reports whether m is a plain Bot API method name.
func validMethod(m string) bool {
	if m == "" || len(m) > 64 {
		return false
	}
	for i := range len(m) {
		b := m[i]
		if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') {
			return false
		}
	}
	return true
}

// parseBaseURL validates a Bot API base URL and returns it without a
// trailing slash.
func parseBaseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: cannot parse", ErrInvalidBaseURL)
	}
	switch {
	case u.Scheme != "https" && u.Scheme != "http", u.Host == "", u.Opaque != "":
		return "", fmt.Errorf("%w: must be an absolute https URL", ErrInvalidBaseURL)
	case u.User != nil, u.RawQuery != "", u.ForceQuery, u.Fragment != "":
		return "", fmt.Errorf("%w: must not contain credentials, a query or a fragment", ErrInvalidBaseURL)
	case u.Scheme == "http" && !isLoopback(u.Hostname()):
		return "", fmt.Errorf("%w: plain http is allowed only for a loopback host", ErrInvalidBaseURL)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}
