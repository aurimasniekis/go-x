package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/ratelimit"
)

// Codes of the problems this package adds to apperr's. [Status] maps them.
const (
	// CodeInvalidCredentials means a username and password, or a password
	// given for reauthentication, did not match (401).
	CodeInvalidCredentials apperr.Code = "invalid_credentials" //nolint:gosec // an error code, not a credential
	// CodeInvalidCode means a TOTP or recovery code was wrong, or already
	// used (401).
	CodeInvalidCode apperr.Code = "invalid_code"
	// CodeCSRFFailed means an unsafe request was refused by the same-origin
	// or CSRF check (403). The client should fetch /me for a fresh token.
	CodeCSRFFailed apperr.Code = "csrf_failed"
)

// Status maps this package's codes to HTTP statuses and every other code to
// 0. Put it in an [apperr.ProblemWriter] you give to [WithProblemWriter]:
//
//	pw := &apperr.ProblemWriter{Status: webapi.Status}
func Status(c apperr.Code) int {
	if c == CodeInvalidCredentials || c == CodeInvalidCode {
		return http.StatusUnauthorized
	}
	if c == CodeCSRFFailed {
		return http.StatusForbidden
	}
	return 0
}

// TokenScope is the scope of API tokens: the permissions the token may
// exercise, always a subset of its owner's. Build the service's
// token.Manager[TokenScope] and pass it in [Config.Tokens].
type TokenScope struct {
	Permissions []rbac.Permission `json:"permissions"`
}

// Config holds the collaborators every [API] needs. The zero Config is not
// usable; see each field for what is required.
type Config struct {
	// PublicURL is the origin the SPA is served from, such as
	// "https://app.example.com". Required. Unsafe requests must come from it
	// (Origin or Sec-Fetch-Site); cookies are Secure when it is https.
	PublicURL string
	// Users is the service's user store. Required.
	Users UserStore
	// Sessions issues and checks the browser sessions. Required.
	Sessions *session.Manager
	// RBAC answers which permissions a user holds. Required.
	RBAC *rbac.Engine
	// Domain is the RBAC domain of the service's users. Required.
	Domain string
	// RecoveryKey keys the digests of recovery codes and the public IDs of
	// linked identities (GET /identities, DELETE /identities/{id}), at least
	// 32 random bytes of a persistent secret. Required.
	RecoveryKey []byte
	// Hasher hashes and verifies passwords. Default: a zero password.Hasher
	// (Argon2id with the library defaults).
	Hasher *password.Hasher
	// Tokens issues API tokens. When nil, the token endpoints are not
	// mounted and [API.Bearer] refuses every token.
	Tokens *token.Manager[TokenScope]
}

// Option configures an [API]. Options are applied in order.
type Option func(*settings)

type provider struct {
	oidc.Provider
	label string
}

type settings struct {
	prefix      string
	cookie      *session.Cookie
	log         *slog.Logger
	rec         *audit.Recorder
	throttle    *ratelimit.Backoff
	now         func() time.Time
	totp        otp.TOTP
	issuer      string
	sealer      Sealer
	clientIP    func(*http.Request) netip.Addr
	pw          *apperr.ProblemWriter
	loopback    bool
	oidc        *oidc.Client
	providers   []provider
	jit         *oidc.JITRules
	ssoSuccess  string
	ssoFailure  string
	linkSuccess string
	linkFailure string

	reauthSuccess string
	reauthFailure string
	ssoFlowParam  bool
	tokenTTL      time.Duration
	tokenMaxTTL   time.Duration
	startRate     float64
	startBurst    int
	ssoMFA        bool
	strict        bool
	optionErrors  []error
}

// WithPrefix sets the path the endpoints are mounted under. Default: "/auth".
func WithPrefix(prefix string) Option {
	return func(s *settings) {
		if !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, "{}?# ") {
			s.optionErrors = append(s.optionErrors, fmt.Errorf("%w: prefix %q", ErrInvalidOption, prefix))
			return
		}
		s.prefix = prefix
	}
}

// WithCookie sets the session cookie. Default: name "session", Secure when
// [Config.PublicURL] is https. Cookies are always HttpOnly, Path=/.
func WithCookie(c session.Cookie) Option { return func(s *settings) { s.cookie = &c } }

// WithLogger sets the logger for internal errors. Default: none (silent).
// Passwords, codes, tokens and secrets are never logged.
func WithLogger(l *slog.Logger) Option { return func(s *settings) { s.log = l } }

// WithRecorder sets where audit events go. Default: none; events are dropped.
func WithRecorder(r *audit.Recorder) Option { return func(s *settings) { s.rec = r } }

// WithThrottle sets the Backoff that throttles password and code guesses,
// per account and per network. Default: an in-memory Backoff with its
// defaults, which forgets on restart and is not shared between processes;
// give a persistent one in production.
func WithThrottle(b *ratelimit.Backoff) Option { return func(s *settings) { s.throttle = b } }

// WithClock sets the time source of TOTP checks and the default throttle.
// Default: time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *settings) {
		if now != nil {
			s.now = now
		}
	}
}

// WithTOTP sets the TOTP settings. Default: the zero otp.TOTP (6 digits,
// 30 seconds, one step of drift each way).
func WithTOTP(t otp.TOTP) Option { return func(s *settings) { s.totp = t } }

// WithIssuer sets the issuer shown by authenticator apps. Default: the host
// of [Config.PublicURL].
func WithIssuer(name string) Option { return func(s *settings) { s.issuer = name } }

// WithSealer seals TOTP secrets before they reach the [UserStore], bound to
// the user's ID. Default: none, so secrets are stored as given: always set
// one in production (keyring.Keyring.Sealer fits).
func WithSealer(sl Sealer) Option { return func(s *settings) { s.sealer = sl } }

// WithClientIP sets how the client's network address is found, for
// throttling, sessions and audit (an address already in the context's audit
// metadata wins for audit, see [API.Browser]). Default: the request's RemoteAddr. When the
// function returns no valid address (the zero netip.Addr), throttled
// endpoints fail closed with 503 rather than put every such client in one
// shared bucket, so make sure it always yields an address. Behind a
// reverse proxy, give a function that reads the address your trusted proxy
// layer resolved; never read X-Forwarded-For here without trusting the proxy.
func WithClientIP(f func(*http.Request) netip.Addr) Option {
	return func(s *settings) {
		if f != nil {
			s.clientIP = f
		}
	}
}

// WithProblemWriter sets the writer of error responses. Default: a writer
// with [Status] that logs 5xx causes to the logger. A custom writer must map
// this package's codes: set its Status to [Status] (or wrap it).
func WithProblemWriter(pw *apperr.ProblemWriter) Option { return func(s *settings) { s.pw = pw } }

// WithLoopbackAlias lets pages opened on a loopback alias of
// [Config.PublicURL] (localhost and 127.0.0.1) pass the origin check. For
// local development only.
func WithLoopbackAlias(on bool) Option { return func(s *settings) { s.loopback = on } }

// WithOIDC enables SSO: the client runs the flows and each provider appears
// on the sign-in page. Provider IDs are used in URLs, so they must match
// [a-z0-9][a-z0-9_-]{0,31}; labels are the buttons' text.
//
// Every flow, sign-in, reauthentication and linking alike, sends its own
// provider's callback as redirect_uri: "<PublicURL><prefix>/sso/<id>/callback".
// Register exactly that URI at each identity provider. The client needs no
// [oidc.WithRedirectURI]; one set there is overridden for these flows.
func WithOIDC(c *oidc.Client, providers ...SSOProvider) Option {
	return func(s *settings) {
		s.oidc = c
		for i := range providers {
			p := &providers[i]
			if !providerIDRE.MatchString(p.Provider.ID) || c == nil {
				s.optionErrors = append(s.optionErrors, fmt.Errorf("%w: SSO provider ID %q", ErrInvalidOption, p.Provider.ID))
				continue
			}
			s.providers = append(s.providers, provider{Provider: p.Provider, label: p.Label})
		}
	}
}

// SSOProvider is one configured identity provider and its button label.
type SSOProvider struct {
	// Provider is the OIDC provider configuration; Provider.ID names it in
	// URLs.
	Provider oidc.Provider
	// Label is the text of the sign-in button. Default: the provider ID.
	Label string
}

var providerIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// WithJIT turns on just-in-time account creation for first SSO sign-ins that
// satisfy the rules ([UserStore.CreateFederated] is then called). Default:
// off: an SSO identity with no linked user is refused. Accounts are never
// linked by e-mail address.
func WithJIT(r oidc.JITRules) Option { return func(s *settings) { s.jit = &r } }

// WithSSOPaths sets the SPA paths the browser is sent to after an SSO flow:
// success is where to go when the flow carried no (safe) next path, failure
// is where errors land, with the query flag sso_error=<failed|denied|
// unavailable|not_allowed|linked_elsewhere|rate_limited>. "failed" also
// covers errors of the service itself, such as a store that can't be reached:
// the callback redirects for these too. Defaults: "/" and "/login". Link and
// reauth flows use these too, unless [WithSSOLinkPaths] or [WithSSOReauthPaths] say
// otherwise; [WithSSOFlowParam] tells the flows apart in the redirect.
func WithSSOPaths(success, failure string) Option {
	return func(s *settings) {
		for _, p := range []string{success, failure} {
			if _, ok := session.SafeRedirect(p); !ok {
				s.optionErrors = append(s.optionErrors, fmt.Errorf("%w: SSO path %q", ErrInvalidOption, p))
				return
			}
		}
		s.ssoSuccess, s.ssoFailure = success, failure
	}
}

// WithSSOLinkPaths sets the SPA paths the browser is sent to after linking an
// SSO identity (POST /sso/{provider}/link): success where the flow carried no
// (safe) next path, failure for errors, with the same sso_error flags as
// [WithSSOPaths]. A signed-in user whose link fails then lands in the
// account settings, not on the sign-in page. An empty path keeps the one of
// [WithSSOPaths]. Default: both empty.
func WithSSOLinkPaths(success, failure string) Option {
	return func(s *settings) {
		if !validFlowPaths(s, success, failure) {
			return
		}
		s.linkSuccess, s.linkFailure = success, failure
	}
}

// WithSSOReauthPaths is [WithSSOLinkPaths] for reauthentication
// (GET /sso/{provider}/start?reauth=1).
func WithSSOReauthPaths(success, failure string) Option {
	return func(s *settings) {
		if !validFlowPaths(s, success, failure) {
			return
		}
		s.reauthSuccess, s.reauthFailure = success, failure
	}
}

// validFlowPaths checks the paths of a per-flow option: each is empty (use
// the general one) or a safe local path.
func validFlowPaths(s *settings, paths ...string) bool {
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, ok := session.SafeRedirect(p); !ok {
			s.optionErrors = append(s.optionErrors, fmt.Errorf("%w: SSO path %q", ErrInvalidOption, p))
			return false
		}
	}
	return true
}

// WithSSOFlowParam adds sso_flow=login|link|reauth to every SSO failure
// redirect, next to sso_error, so one failure path can tell the flows apart.
// Default: off, the redirect carries sso_error only.
func WithSSOFlowParam(on bool) Option { return func(s *settings) { s.ssoFlowParam = on } }

// WithSSOStartLimit sets how fast one network may begin SSO flows: rate
// starts per second on average, with bursts of up to burst. Each start stores
// a flow record (see oidc's store limits), so this also bounds how much one
// client can add to the flow store; a start over the limit is redirected to
// the failure path with sso_error=rate_limited and a Retry-After header. A
// link start (POST /sso/{provider}/link) is a JSON endpoint and answers 429
// problem+json with Retry-After instead.
// Default: one start every 2 seconds, bursts of 10. Non-positive values are
// refused.
func WithSSOStartLimit(rate float64, burst int) Option {
	return func(s *settings) {
		if rate <= 0 || burst < 1 {
			s.optionErrors = append(s.optionErrors, fmt.Errorf("%w: SSO start limit %v/s, burst %d", ErrInvalidOption, rate, burst))
			return
		}
		s.startRate, s.startBurst = rate, burst
	}
}

// WithSSOSecondFactor makes an SSO sign-in of a user whose local two-factor
// authentication is on start a limited session, like a password sign-in: the
// user must still send a TOTP or recovery code to POST /login/2fa. Default:
// off, because a corporate identity provider normally enforces its own
// second factor. Turn it on for providers that do not (consumer providers).
func WithSSOSecondFactor(on bool) Option { return func(s *settings) { s.ssoMFA = on } }

// WithTokenTTL sets the lifetime of API tokens issued without a request for
// one, and the longest a client may ask for. Defaults: 30 days and 365 days.
// The token manager's own bounds apply as well.
func WithTokenTTL(def, maxTTL time.Duration) Option {
	return func(s *settings) {
		if def <= 0 || maxTTL < def {
			s.optionErrors = append(s.optionErrors, fmt.Errorf("%w: token TTL %s, max %s", ErrInvalidOption, def, maxTTL))
			return
		}
		s.tokenTTL, s.tokenMaxTTL = def, maxTTL
	}
}

// API is the JSON sign-in API. Create it with [New]; it is safe for
// concurrent use if its collaborators are.
type API struct {
	cfg      Config
	set      settings
	cookie   session.Cookie
	hasher   *password.Hasher
	secure   bool
	pw       *apperr.ProblemWriter
	throttle *ratelimit.Backoff
	start    *ratelimit.Bucket
	handler  http.Handler
}

// New checks the configuration and builds the API. It returns an error
// wrapping [ErrInvalidOption] for a missing collaborator, an invalid public
// URL, a short recovery key or a bad option.
func New(cfg Config, opts ...Option) (*API, error) {
	set := settings{
		prefix: "/auth", now: time.Now, ssoSuccess: "/", ssoFailure: "/login", startRate: 0.5, startBurst: 10,
		tokenTTL: 30 * 24 * time.Hour, tokenMaxTTL: 365 * 24 * time.Hour,
	}
	for _, o := range opts {
		o(&set)
	}
	if err := errors.Join(set.optionErrors...); err != nil {
		return nil, err
	}
	pub, err := url.Parse(cfg.PublicURL)
	switch {
	case err != nil || (pub.Scheme != "http" && pub.Scheme != "https") || pub.Host == "" || pub.Path != "" && pub.Path != "/":
		return nil, fmt.Errorf("%w: PublicURL %q is not an http(s) origin", ErrInvalidOption, cfg.PublicURL)
	case cfg.Users == nil || cfg.Sessions == nil || cfg.RBAC == nil || cfg.Domain == "":
		return nil, fmt.Errorf("%w: Users, Sessions, RBAC and Domain are required", ErrInvalidOption)
	case len(cfg.RecoveryKey) < 32:
		return nil, fmt.Errorf("%w: RecoveryKey must be at least 32 bytes", ErrInvalidOption)
	case set.strict && set.rec == nil:
		return nil, fmt.Errorf("%w: WithStrictAudit needs WithRecorder", ErrInvalidOption)
	}
	a := &API{cfg: cfg, set: set, secure: pub.Scheme == "https", hasher: cfg.Hasher}
	if a.hasher == nil {
		a.hasher = new(password.Hasher)
	}
	if set.cookie != nil {
		a.cookie = *set.cookie
	} else {
		a.cookie = session.Cookie{Name: "session", Secure: a.secure}
	}
	if a.set.issuer == "" {
		a.set.issuer = pub.Hostname()
	}
	if a.set.clientIP == nil {
		a.set.clientIP = remoteAddr
	}
	if a.set.log == nil {
		a.set.log = slog.New(slog.DiscardHandler)
	}
	a.throttle = set.throttle
	if a.throttle == nil {
		a.throttle = ratelimit.NewBackoff(ratelimit.NewMemoryStore(), ratelimit.WithClock(set.now))
	}
	a.start = ratelimit.NewBucket(set.startRate, set.startBurst, ratelimit.WithClock(set.now))
	a.pw = set.pw
	if a.pw == nil {
		a.pw = &apperr.ProblemWriter{Status: Status, Logger: a.set.log}
	}
	a.handler = a.buildHandler()
	return a, nil
}

func remoteAddr(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// Handler returns the handler of every endpoint under the prefix, behind the
// browser chain ([API.Browser]). Mount it at prefix+"/" on any router.
func (a *API) Handler() http.Handler { return a.handler }

// Mount registers [API.Handler] on mux at the prefix.
func (a *API) Mount(mux *http.ServeMux) { mux.Handle(a.set.prefix+"/", a.handler) }

// Prefix returns the path the endpoints are mounted under.
func (a *API) Prefix() string { return a.set.prefix }

// ---- request plumbing ------------------------------------------------------

// maxBody is the largest JSON body the API reads.
const maxBody = 64 << 10

// decode reads a JSON request body into v: application/json only, at most
// maxBody bytes, no unknown fields, no trailing data.
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return apperr.New(apperr.CodeForStatus(http.StatusUnsupportedMediaType), "Content-Type must be application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return apperr.New(apperr.CodeInvalid, "the request body is not valid JSON for this endpoint")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return apperr.New(apperr.CodeInvalid, "the request body has trailing data")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// fail writes err as problem+json.
func (a *API) fail(w http.ResponseWriter, r *http.Request, err error) {
	if werr := a.pw.Write(w, r, err); werr != nil {
		a.set.log.ErrorContext(r.Context(), "webapi: write problem", "err", werr)
	}
}

func (a *API) now() time.Time { return a.set.now() }

func (a *API) ip(r *http.Request) netip.Addr { return a.set.clientIP(r) }

// ipKey is the throttle key of the client's network.
func (a *API) ipKey(r *http.Request) string { return "ip:" + ratelimit.IPKey(a.ip(r).String()) }

// attempt starts a throttled credential check. It returns a rate_limited
// error (with Retry-After) when the keys are blocked, and an unavailable
// error when the throttle itself fails: guessing is never allowed unthrottled.
func (a *API) attempt(r *http.Request, keys ...string) (*ratelimit.BackoffAttempt, error) {
	if !a.ip(r).IsValid() {
		// One shared "ip:" key would let any client throttle all the others.
		a.set.log.ErrorContext(r.Context(), "webapi: no valid client address; refusing a throttled request (see WithClientIP)")
		return nil, apperr.New(apperr.CodeUnavailable, "try again later")
	}
	at, err := a.throttle.Attempt(r.Context(), keys...)
	if err != nil {
		a.set.log.ErrorContext(r.Context(), "webapi: throttle", "err", err)
		return nil, apperr.New(apperr.CodeUnavailable, "try again later")
	}
	if !at.Allowed {
		e := apperr.New(apperr.CodeRateLimited, "too many attempts, wait and try again")
		e.RetryAfter = max(at.RetryAfter, time.Second)
		return nil, e
	}
	return at, nil
}

// audit records an event of r. A failure is only logged.
func (a *API) audit(r *http.Request, u *User, action string, outcome audit.Outcome, reason string, target audit.Target, details map[string]any) {
	if err := a.record(r, u, action, outcome, reason, target, details); err != nil {
		a.set.log.ErrorContext(r.Context(), "webapi: audit record failed", "action", action, "err", err)
	}
}

// record records an event of r, with u as the actor when it is given.
func (a *API) record(r *http.Request, u *User, action string, outcome audit.Outcome, reason string, target audit.Target, details map[string]any) error {
	// A client that disconnects must not drop the security event.
	ctx := actorContext(a.metaContext(context.WithoutCancel(r.Context()), r), u)
	return a.set.rec.Record(ctx, audit.Event{Action: action, Outcome: outcome, Reason: reason, Target: target, Details: details})
}

// actorContext makes u the audit actor of ctx. The middleware's actor, when it
// is this user, says more (how and in which session they acted) and stays.
func actorContext(ctx context.Context, u *User) context.Context {
	if cur, ok := audit.ActorFrom(ctx); u != nil && (!ok || cur.Kind != audit.KindUser || cur.ID != u.ID) {
		return audit.WithActor(ctx, audit.Actor{Kind: audit.KindUser, ID: u.ID, Name: u.Username})
	}
	return ctx
}

// internal wraps err as the generic internal error: clients see a fixed
// message, the cause reaches the problem writer's logger. A canceled or
// timed-out context is not a server fault, so it keeps its own code
// ([apperr.CodeCanceled], [apperr.CodeDeadlineExceeded]).
func (a *API) internal(what string, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return apperr.Wrap(apperr.CodeCanceled, fmt.Errorf("%s: %w", what, err), "request canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return apperr.Wrap(apperr.CodeDeadlineExceeded, fmt.Errorf("%s: %w", what, err), "deadline exceeded")
	}
	return apperr.Wrap(apperr.CodeInternal, fmt.Errorf("%s: %w", what, err), "something went wrong")
}
