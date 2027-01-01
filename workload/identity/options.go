package identity

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/token"
)

// Defaults and bounds of a [Manager].
const (
	// DefaultEnrollmentTTL is how long an enrollment token works.
	DefaultEnrollmentTTL = 10 * time.Minute
	// DefaultLeaseTTL is how long a lease lasts after enrollment or renewal.
	DefaultLeaseTTL = 15 * time.Minute
	// DefaultMaxLifetime is how long after enrollment a lease can be renewed.
	DefaultMaxLifetime = 30 * 24 * time.Hour
	// DefaultTokenPrefix starts every token: enrollment tokens are
	// "wl_enroll_..." and lease tokens "wl_lease_...".
	DefaultTokenPrefix = "wl"
	// MinTTL is the shortest enrollment or lease lifetime.
	MinTTL = time.Second
	// MaxTTL is the longest enrollment or lease lifetime.
	MaxTTL = token.DefaultMaxTTL
	// MaxCIDRs is the largest number of [EnrollmentInput.CIDRs].
	MaxCIDRs = 64
)

// Action is an operation whose audit record is required unless
// [WithBestEffortAudit] names it. The value is the action of the audit event.
type Action string

// Audited actions. Revocation is audited too, as "workload.revoke" and
// "workload.lease.revoke", always on a best-effort basis: a broken audit sink
// must not keep a credential alive.
const (
	ActionCreateEnrollment Action = "workload.enrollment.create"
	ActionEnroll           Action = "workload.enroll"
	ActionRenew            Action = "workload.renew"
)

const (
	actionRevoke      = "workload.revoke"
	actionRevokeLease = "workload.lease.revoke"
)

// Recorder writes audit events. [*audit.Recorder] implements it. A nil error
// means the event is recorded.
type Recorder interface {
	Record(ctx context.Context, e audit.Event) error
}

// Revocation says what a [Manager.Revoke] or [Manager.RevokeLease] call ended,
// for closing what is still open under those leases. When Err is set the lists
// may be empty or incomplete: close everything of the tenant and workload.
type Revocation struct {
	// Tenant and WorkloadID name the workload.
	Tenant     string
	WorkloadID string
	// LeaseIDs are the leases the call set out to revoke: every unrevoked one
	// it found. If the call also returned an error, some of them may still
	// work. It can be empty.
	LeaseIDs []string
	// EnrollmentIDs are the unused enrollments Revoke set out to revoke.
	EnrollmentIDs []string
	// Err is the error the call returns, nil when it did what it set out to do.
	Err error
}

// Option configures a [Manager].
type Option func(*config) error

type config struct {
	enrollmentTTL time.Duration
	leaseTTL      time.Duration
	maxLifetime   time.Duration
	prefix        string
	hasher        token.Hasher
	now           func() time.Time
	recorder      Recorder
	bestEffort    map[Action]bool
	onRevoke      func(context.Context, Revocation)
	logger        *slog.Logger
}

// WithEnrollmentTTL sets how long an enrollment token works, from [MinTTL] to
// [MaxTTL]. It is also the longest [EnrollmentInput.TTL]. Default:
// [DefaultEnrollmentTTL].
func WithEnrollmentTTL(d time.Duration) Option {
	return func(c *config) error {
		c.enrollmentTTL = d
		return checkTTL("enrollment lifetime", d)
	}
}

// WithLeaseTTL sets how long a lease lasts after enrollment or renewal, from
// [MinTTL] to [MaxTTL] and no longer than the maximum lifetime. Default:
// [DefaultLeaseTTL].
func WithLeaseTTL(d time.Duration) Option {
	return func(c *config) error {
		c.leaseTTL = d
		return checkTTL("lease lifetime", d)
	}
}

// WithMaxLifetime sets how long after enrollment a lease can be renewed; after
// that the workload needs a new enrollment. It is applied when a lease is
// issued or renewed, so lowering it does not shorten running leases until they
// renew. Default: [DefaultMaxLifetime].
func WithMaxLifetime(d time.Duration) Option {
	return func(c *config) error {
		if d < MinTTL {
			return fmt.Errorf("%w: maximum lifetime %s is shorter than %s", ErrInvalidOption, d, MinTTL)
		}
		c.maxLifetime = d
		return nil
	}
}

func checkTTL(what string, d time.Duration) error {
	if d < MinTTL || d > MaxTTL {
		return fmt.Errorf("%w: %s %s outside %s to %s", ErrInvalidOption, what, d, MinTTL, MaxTTL)
	}
	return nil
}

// WithTokenPrefix sets the first part of every token, for example the name of
// the application, under the rules of [token.NewFormat]. Changing it makes
// every token already issued unusable. Default: [DefaultTokenPrefix].
func WithTokenPrefix(prefix string) Option {
	return func(c *config) error {
		c.prefix = prefix
		return nil
	}
}

// WithHasher sets how tokens are digested for lookup, for example a
// [token.HMACHasher] with a server-side key. By default each kind of token
// uses [token.NewSHA256] with its prefix.
func WithHasher(h token.Hasher) Option {
	return func(c *config) error {
		if h == nil {
			return fmt.Errorf("%w: nil hasher", ErrInvalidOption)
		}
		c.hasher = h
		return nil
	}
}

// WithClock sets the source of the current time. Default: [time.Now].
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		c.now = now
		return nil
	}
}

// WithAudit records enrollments, renewals and revocations in r. The records of
// the [Action] operations are required: when r returns an error the operation
// fails with [ErrAudit]. The manager calls r synchronously and sets no time
// limit, so r must bound its own writes. Authentication and refused attempts
// are not recorded. Default: nothing is recorded.
func WithAudit(r Recorder) Option {
	return func(c *config) error {
		if r == nil {
			return fmt.Errorf("%w: nil recorder", ErrInvalidOption)
		}
		c.recorder = r
		return nil
	}
}

// WithBestEffortAudit lets the named operations go on when their audit record
// cannot be written. Each lost record is counted (see [Manager.AuditLosses])
// and logged (see [WithLogger]). An unknown action makes [New] fail.
func WithBestEffortAudit(actions ...Action) Option {
	return func(c *config) error {
		for _, a := range actions {
			switch a {
			case ActionCreateEnrollment, ActionEnroll, ActionRenew:
				c.bestEffort[a] = true
			default:
				return fmt.Errorf("%w: unknown audit action %q", ErrInvalidOption, a)
			}
		}
		return nil
	}
}

// WithOnRevoke calls fn from [Manager.Revoke] and [Manager.RevokeLease], so
// that a server can close what is open under the revoked leases. fn is also
// called when revoking failed, with [Revocation.Err] set, and then the server
// must close everything of that tenant and workload. It is not called when the
// call was refused before it began: invalid claims, a context that had ended,
// or a lease that RevokeLease did not find or could not look up.
//
// fn runs after all the store writes, so it can be as late as their time limits
// allow. It runs synchronously and must return quickly. Its context carries the
// values of the caller's but not its cancellation, and expires after 10
// seconds. The audit record is written after it, also if it panics. It only
// reports calls on this Manager: not expiry, and not
// revocations made by another process. Recheck long-lived connections with
// [Manager.Validate] as well. Default: none.
func WithOnRevoke(fn func(ctx context.Context, r Revocation)) Option {
	return func(c *config) error {
		if fn == nil {
			return fmt.Errorf("%w: nil revocation hook", ErrInvalidOption)
		}
		c.onRevoke = fn
		return nil
	}
}

// WithLogger logs lost audit records and failed cleanups. No token is ever
// logged. Default: silent.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) error {
		if l == nil {
			return fmt.Errorf("%w: nil logger", ErrInvalidOption)
		}
		c.logger = l
		return nil
	}
}
