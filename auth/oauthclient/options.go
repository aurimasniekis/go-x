package oauthclient

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"golang.org/x/oauth2"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
)

// Defaults of the [Manager] options.
const (
	// DefaultProvider is the provider name records are stored under.
	DefaultProvider = "default"
	// DefaultLeeway is how long before its expiry an access token is
	// refreshed.
	DefaultLeeway = time.Minute
	// DefaultLifetime is the assumed life of an access token whose response
	// names none, when there is a refresh token.
	DefaultLifetime = time.Hour
	// DefaultTimeout bounds one refresh or revocation, retries included.
	DefaultTimeout = 30 * time.Second
	// DefaultFlowLifetime is how long the user has to come back from the
	// provider.
	DefaultFlowLifetime = 10 * time.Minute
	// DefaultMaxAttempts is how many times a refresh that fails transiently
	// is tried.
	DefaultMaxAttempts = 3
)

// DefaultRetryPolicy returns the delays between the attempts of a refresh:
// 200ms, doubling, at most 5s, with 20% jitter.
func DefaultRetryPolicy() backoff.Policy {
	return backoff.Policy{Base: 200 * time.Millisecond, Max: 5 * time.Second, Factor: 2, Jitter: 0.2}
}

// Option configures [New].
type Option func(*config)

type config struct {
	provider      string
	http          *http.Client
	clock         clock.Clock
	leeway        time.Duration
	lifetime      time.Duration
	timeout       time.Duration
	flowLifetime  time.Duration
	attempts      int
	retry         backoff.Policy
	revocationURL string
	needsReauth   func(error) bool
	logger        *slog.Logger
}

// WithProvider names the provider this manager's records belong to, so that
// managers of several providers can share one store. Default:
// [DefaultProvider]. It must not be empty.
func WithProvider(name string) Option { return func(c *config) { c.provider = name } }

// WithHTTPClient sets the client for the token and revocation endpoints,
// whose Transport also carries the requests of [Manager.Client]. A client
// without a CheckRedirect is copied and told not to follow redirects, which
// would resend credentials elsewhere. Default: a client with a 30s timeout.
func WithHTTPClient(hc *http.Client) Option { return func(c *config) { c.http = hc } }

// WithClock sets the source of time and retry timers. Default:
// [clock.System].
func WithClock(cl clock.Clock) Option { return func(c *config) { c.clock = cl } }

// WithLeeway sets how long before expiry an access token is refreshed.
// Default: [DefaultLeeway]. Zero means at expiry; it must not be negative.
func WithLeeway(d time.Duration) Option { return func(c *config) { c.leeway = d } }

// WithDefaultLifetime sets the assumed life of an access token whose response
// has no expires_in. Default: [DefaultLifetime]. It must be positive.
func WithDefaultLifetime(d time.Duration) Option { return func(c *config) { c.lifetime = d } }

// WithTimeout bounds one refresh or revocation, retries included. Default:
// [DefaultTimeout]. It must be positive.
func WithTimeout(d time.Duration) Option { return func(c *config) { c.timeout = d } }

// WithFlowLifetime sets how long a [Manager.Connect] stays valid. Default:
// [DefaultFlowLifetime]. It must be positive.
func WithFlowLifetime(d time.Duration) Option { return func(c *config) { c.flowLifetime = d } }

// WithRetry sets how often and how long apart a transiently failing refresh
// or revocation is tried: at most attempts times in total (at least 1), with
// the delays of p. Default: [DefaultMaxAttempts] and [DefaultRetryPolicy].
func WithRetry(attempts int, p backoff.Policy) Option {
	return func(c *config) { c.attempts, c.retry = attempts, p }
}

// WithRevocationURL sets the provider's RFC 7009 revocation endpoint, which
// [Manager.Disconnect] calls. Default: none, so nothing is revoked.
func WithRevocationURL(u string) Option { return func(c *config) { c.revocationURL = u } }

// WithClassifier sets the function that decides whether a refresh error means
// the refresh token is dead and the account needs to be connected again. It
// gets the error of golang.org/x/oauth2, usually an *oauth2.RetrieveError,
// whose body may hold secrets. It replaces the default, [IsInvalidGrant]; a
// function that wants both must call it. Nil keeps the default.
func WithClassifier(needsReauth func(error) bool) Option {
	return func(c *config) {
		if needsReauth != nil {
			c.needsReauth = needsReauth
		}
	}
}

// WithLogger sets the logger for refresh failures and state changes. Tokens
// are never logged. Default: silent.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }

// IsInvalidGrant reports whether err is a token endpoint response with the
// error code invalid_grant (RFC 6749 section 5.2). It is the default
// classifier of [WithClassifier].
func IsInvalidGrant(err error) bool {
	re, ok := errors.AsType[*oauth2.RetrieveError](err)
	return ok && re.ErrorCode == "invalid_grant"
}
