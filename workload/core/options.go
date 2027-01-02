package workload

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// The defaults of the options.
const (
	DefaultPreflightTTL  = 10 * time.Minute
	DefaultRevokeTimeout = 30 * time.Second
)

// Option configures a [Runner].
type Option func(*config) error

type config struct {
	profile       isolation.Profile
	public        trust.Bundle
	preflightTTL  time.Duration
	revokeTimeout time.Duration
	now           func() time.Time
	log           *slog.Logger
}

func invalidOption(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, args...))
}

// WithProfile states, once for every workload, what the platform may do
// without: each waiver with its reason, and the support states that are
// acceptable. A [Spec] can narrow it and not widen it. Default: the zero
// isolation.Profile, which demands everything.
//
// New refuses a waiver of an unknown guarantee, or with a reason that has no
// letter or digit. A waiver covers only what could not be shown: a platform
// refuses what an attempt reached, unless it was told otherwise itself.
func WithProfile(p isolation.Profile) Option {
	p = cloneProfile(p)
	return func(c *config) error {
		for g, reason := range p.Waive {
			if !slices.Contains(isolation.Guarantees(), g) {
				return invalidOption("waiver of the unknown guarantee %q", g)
			}
			if !strings.ContainsFunc(reason, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
				return invalidOption("waiver of %q without a reason", g)
			}
		}
		c.profile = cloneProfile(p)
		return nil
	}
}

// WithPublicRoots adds the public CA roots to the file that replaces what the
// programs of a workload trust. Default: none, so that programs which follow
// the variables of the file trust only the roots of the [Grant]; a connection
// that the gateway lets pass without inspection then fails its certificate
// check.
func WithPublicRoots(b trust.Bundle) Option {
	return func(c *config) error {
		if b.Len() == 0 {
			return invalidOption("empty public roots")
		}
		c.public = b
		return nil
	}
}

// WithPreflightTTL sets how long [Runner.Start] trusts a successful check of
// the platform with the same profile. 0 checks before every start. Default
// [DefaultPreflightTTL]. The platform checks every workload anyway when it
// prepares it.
func WithPreflightTTL(d time.Duration) Option {
	return func(c *config) error {
		if d < 0 {
			return invalidOption("negative preflight lifetime")
		}
		c.preflightTTL = d
		return nil
	}
}

// WithRevokeTimeout bounds one call of [Grant.Revoke], the wait of
// [Workload.Revoke] and [Workload.Close] for the revocation, and removing what
// a failed start left. Default [DefaultRevokeTimeout].
func WithRevokeTimeout(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return invalidOption("the revoke timeout has to be positive")
		}
		c.revokeTimeout = d
		return nil
	}
}

// WithClock sets the source of the current time, for generation numbers, the
// age of a preflight and the expiry of a token. Default: time.Now.
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return invalidOption("nil clock")
		}
		c.now = now
		return nil
	}
}

// WithLogger logs what happens outside of a call: a token that could not be
// renewed, a grant that could not be revoked, and cleanup that failed during a
// panic. No token is logged. Default: silent.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) error {
		if l == nil {
			return invalidOption("nil logger")
		}
		c.log = l
		return nil
	}
}
