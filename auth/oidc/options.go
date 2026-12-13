package oidc

import (
	"io"
	"log/slog"
	"net/http/cookiejar"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// Limits and defaults of the client.
const (
	// DefaultStateTTL is how long a started flow stays valid: 5 minutes.
	DefaultStateTTL = 5 * time.Minute
	// MaxStateTTL is the longest state lifetime [WithStateTTL] accepts.
	MaxStateTTL = 10 * time.Minute
	// DefaultSkew is the clock skew tolerated in token times: 30 seconds.
	DefaultSkew = 30 * time.Second
	// MaxSkew is the largest skew [WithSkew] accepts.
	MaxSkew = 60 * time.Second
	// DefaultJWKSMinRefetch is the shortest interval between two fetches of
	// a provider's key set: 10 seconds.
	DefaultJWKSMinRefetch = 10 * time.Second
	// DefaultDiscoveryTTL is how long discovery is cached: 1 hour.
	DefaultDiscoveryTTL = time.Hour
)

type config struct {
	redirectURI  string
	stateTTL     time.Duration
	skew         time.Duration
	minRefetch   time.Duration
	discoveryTTL time.Duration
	algs         []string
	sealer       Sealer
	policy       netpolicy.Policy
	psl          cookiejar.PublicSuffixList
	now          func() time.Time
	logger       *slog.Logger
	namespace    string
	key          []byte
	rand         io.Reader
}

// Option configures a [Client].
type Option func(*config)

// WithRedirectURI sets the default redirect URI sent in authorization
// requests and token exchanges. It must be registered with the provider.
// [StartInput.RedirectURI] overrides it per flow. Default: none, so one of
// the two is required.
func WithRedirectURI(uri string) Option { return func(c *config) { c.redirectURI = uri } }

// WithStateTTL sets how long a started flow stays valid. Values above
// [MaxStateTTL] are lowered to it; zero or negative values are ignored.
// Default: [DefaultStateTTL].
func WithStateTTL(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.stateTTL = min(d, MaxStateTTL)
		}
	}
}

// WithSkew sets the clock skew tolerated for exp, iat and nbf. Values above
// [MaxSkew] are lowered to it; negative values are ignored. Default:
// [DefaultSkew].
func WithSkew(d time.Duration) Option {
	return func(c *config) {
		if d >= 0 {
			c.skew = min(d, MaxSkew)
		}
	}
}

// WithJWKSMinRefetch sets the shortest interval between two fetches of a
// provider's key set, which bounds the load an unknown key ID can cause.
// Zero or negative values are ignored. Default: [DefaultJWKSMinRefetch].
func WithJWKSMinRefetch(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.minRefetch = d
		}
	}
}

// WithDiscoveryTTL sets how long a provider's discovery document is cached
// before it is fetched again. Zero or negative values are ignored.
// Default: [DefaultDiscoveryTTL].
func WithDiscoveryTTL(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.discoveryTTL = d
		}
	}
}

// WithSigningAlgs narrows the accepted ID token signature algorithms. Only
// "RS256", "ES256" and "EdDSA" exist; other names are ignored, and if none
// is left the default is kept. Default: all three.
func WithSigningAlgs(algs ...string) Option {
	return func(c *config) {
		var keep []string
		for _, a := range algs {
			if allowedAlg(a) {
				keep = append(keep, a)
			}
		}
		if len(keep) > 0 {
			c.algs = keep
		}
	}
}

// WithSealer seals the PKCE verifier before it is stored. Without one the
// verifier is stored as it is; use a sealer whenever the [StateStore] is a
// shared database.
func WithSealer(s Sealer) Option { return func(c *config) { c.sealer = s } }

// WithNetPolicy sets the base network policy for discovery, key sets and
// token requests. Provider settings relax it per provider
// ([Provider.AllowPrivateNetwork], [Provider.CABundlePEM]). Default: the
// zero [netpolicy.Policy]: https only, public addresses only. Tests with
// oidctest use [netpolicy.Policy]{AllowPrivate: true} and allow http.
func WithNetPolicy(p netpolicy.Policy) Option { return func(c *config) { c.policy = p } }

// WithPublicSuffixList supplies the public suffix list (for example
// golang.org/x/net/publicsuffix.List) used to decide whether an endpoint is
// on the issuer's site. Without one a stricter built-in rule applies; see
// [netpolicy.SameSite].
func WithPublicSuffixList(l cookiejar.PublicSuffixList) Option {
	return func(c *config) { c.psl = l }
}

// WithClock sets the time source. Default: [time.Now].
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// WithLogger sets the logger for operational messages (discovery and key
// refreshes). Messages never contain tokens, codes, secrets or claims.
// Default: no logging.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }

// WithNamespace separates this application's state, nonce and binding
// digests from those of another application sharing a store. Default: empty.
func WithNamespace(ns string) Option { return func(c *config) { c.namespace = ns } }

// WithDigestKey makes state, nonce and binding digests keyed (HMAC-SHA-256)
// instead of plain SHA-256, so a leaked store reveals nothing that can be
// checked offline. The key must stay the same across restarts for as long
// as a flow can be pending. Default: none (SHA-256).
func WithDigestKey(key []byte) Option {
	return func(c *config) { c.key = append([]byte(nil), key...) }
}

// WithRandom sets the source of random values (state, nonce, binding and
// the PKCE verifier), for deterministic tests.
// Default: crypto/rand.
func WithRandom(r io.Reader) Option {
	return func(c *config) {
		if r != nil {
			c.rand = r
		}
	}
}

func allowedAlg(a string) bool {
	switch a {
	case "RS256", "ES256", "EdDSA":
		return true
	}
	return false
}
