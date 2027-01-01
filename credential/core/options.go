package credential

import (
	"context"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

// DefaultTimeout limits one provider call.
const DefaultTimeout = 30 * time.Second

// Option configures a [Broker].
type Option func(*config)

type config struct {
	now          func() time.Time
	timeout      time.Duration
	audit        *audit.Recorder
	observer     func(context.Context, Observation)
	publicSuffix func(string) bool
	headers      []string
	loopbackHTTP bool
	bestEffort   bool
}

// WithClock sets the clock that decides whether material has expired. The
// default, also for nil, is time.Now.
func WithClock(now func() time.Time) Option {
	return func(c *config) { c.now = now }
}

// WithTimeout limits one provider call. The default is [DefaultTimeout]; [New]
// refuses a value that is not positive.
func WithTimeout(d time.Duration) Option {
	return func(c *config) { c.timeout = d }
}

// WithAudit records credential use and [Broker.Replace], which records the new
// set before the swap and refuses with [ErrAudit] when that fails. Before [Broker.Attach] returns
// successfully it records a "credential.use" event, and refuses the request
// with [ErrAudit] when that fails (see [WithBestEffortAudit]). Refusals and an
// upstream 401 are recorded too; a failed write of those is counted (see
// [Broker.AuditLost]) and changes nothing else. Events hold the reference,
// tenant, host and method, never the path, the query or the material. A
// request canceled while waiting for the provider is recorded with the reason
// "unavailable". The default, also for nil, records nothing.
func WithAudit(r *audit.Recorder) Option {
	return func(c *config) { c.audit = r }
}

// WithBestEffortAudit lets a credential be used, and [Broker.Replace] swap the
// bindings, when that cannot be recorded. The loss is counted (see
// [Broker.AuditLost]) and, for a use, reported in [Observation.AuditLost]. The
// default is that a record is required.
func WithBestEffortAudit() Option {
	return func(c *config) { c.bestEffort = true }
}

// WithObserver sets a function for metrics and logs. It is called once for
// every [Broker.Attach], once for its done call and once for a redirect that
// [Broker.Transport] refuses, on the caller's goroutine, and must be safe for
// concurrent use.
func WithObserver(fn func(context.Context, Observation)) Option {
	return func(c *config) { c.observer = fn }
}

// WithPublicSuffix sets a check for wildcard hosts: [New] and [Broker.Replace]
// refuse "*.domain" when fn(domain) is true. Use it to apply the Public Suffix
// List, which this module does not carry. It adds to the built-in check, which
// only refuses single labels and common country second levels such as co.uk.
func WithPublicSuffix(fn func(domain string) bool) Option {
	return func(c *config) { c.publicSuffix = fn }
}

// WithCredentialHeaders adds header names that [Broker.Attach] removes from a
// request before it attaches a credential, besides Authorization,
// Proxy-Authorization, Cookie, Api-Key, X-Api-Key, X-Auth-Token,
// X-Goog-Api-Key and Private-Token. Names are matched without case.
func WithCredentialHeaders(names ...string) Option {
	names = slices.Clone(names)
	return func(c *config) { c.headers = append(c.headers, names...) }
}

// WithLoopbackHTTP allows plain http to "localhost" and to loopback IP
// addresses, for tests. The host must still be bound. The default is https
// only.
func WithLoopbackHTTP() Option {
	return func(c *config) { c.loopbackHTTP = true }
}

// Observation describes one step of a credential's use. It holds no secret.
type Observation struct {
	// Done is false for [Broker.Attach] and true for the done call.
	Done bool
	// Tenant and Ref name the credential asked for.
	Tenant, Ref string
	// Host is the destination host, or "" when the request had no valid one.
	Host string
	// Status is the upstream status of a done call; 0 means no response.
	Status int
	// Member is the member of the [Pool] that was used, or "".
	Member string
	// PassedOver counts the pool members this [Broker.Attach] passed over
	// because their provider failed; [Pool.Stats] says which failed.
	PassedOver int
	// Cooldown is how long this done call told Member to rest, or 0.
	Cooldown time.Duration
	// Err is why Attach refused, or nil.
	Err error
	// AuditLost says that an audit record of this step could not be written.
	AuditLost bool
}
