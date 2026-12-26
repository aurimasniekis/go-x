package token

import (
	"context"
	"net/netip"
	"time"
)

// Default settings of a [Manager].
const (
	// DefaultMinTTL is the shortest lifetime [Manager.Issue] accepts.
	DefaultMinTTL = time.Minute
	// DefaultMaxTTL is the longest lifetime [Manager.Issue] accepts.
	DefaultMaxTTL = 366 * 24 * time.Hour
	// DefaultTTL is the lifetime of a token issued with a zero TTL.
	DefaultTTL = 30 * 24 * time.Hour
	// DefaultTouchEvery is how often the last use of a token is written.
	DefaultTouchEvery = time.Minute
	// MaxNameLen is the longest token name in bytes.
	MaxNameLen = 256
	// MaxPurposeLen is the longest token purpose in bytes.
	MaxPurposeLen = 128
)

// Option configures a [Manager]. Options are applied in order.
type Option func(*config)

// config holds the settings options change.
type config struct {
	hasher     Hasher
	now        func() time.Time
	ids        func() string
	minTTL     time.Duration
	maxTTL     time.Duration
	defTTL     time.Duration
	never      bool
	touchEvery time.Duration
	minV4      int
	minV6      int
	audit      func(context.Context, Event)
	ownerCheck func(context.Context, string) error
	scopeCheck any
	// anyChildScope is set by WithAnyChildScope.
	anyChildScope bool
	legacy        []LegacyFormat
	previous      []previousFormat
}

// WithHasher sets how tokens are digested for lookup. The default is
// [NewSHA256] with the format's prefix as domain. Use [NewHMAC] when a
// server-side key is available. A nil hasher keeps the default.
//
// Changing the hasher of an existing store makes every stored token
// unusable unless the new hasher still returns the old digests from
// [Hasher.Digests]; see the key rotation guide.
func WithHasher(h Hasher) Option {
	return func(c *config) {
		if h != nil {
			c.hasher = h
		}
	}
}

// WithTTLBounds sets the shortest and longest lifetime [Manager.Issue]
// accepts. Defaults: [DefaultMinTTL] and [DefaultMaxTTL]. [NewManager]
// fails with [ErrInvalidOption] unless 0 < minTTL <= default TTL <=
// maxTTL.
func WithTTLBounds(minTTL, maxTTL time.Duration) Option {
	return func(c *config) { c.minTTL, c.maxTTL = minTTL, maxTTL }
}

// WithDefaultTTL sets the lifetime of tokens issued with a zero
// [IssueInput.TTL]. Default: [DefaultTTL].
func WithDefaultTTL(d time.Duration) Option {
	return func(c *config) { c.defTTL = d }
}

// WithNeverExpires allows [IssueInput.NeverExpires]. Off by default:
// a token that never expires is a standing credential, so allow it only
// for narrow grants or tokens that are rotated by other means.
func WithNeverExpires(allow bool) Option {
	return func(c *config) { c.never = allow }
}

// WithTouchEvery sets how often [Manager.Authenticate] writes a token's
// last use: only when more than d has passed since the recorded one.
// Default: [DefaultTouchEvery]. Zero writes on every use at a new time.
func WithTouchEvery(d time.Duration) Option {
	return func(c *config) { c.touchEvery = max(d, 0) }
}

// WithClock sets the source of the current time, for tests. Default:
// [time.Now]. A nil function keeps the default.
func WithClock(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// WithIDFunc sets how record IDs are made. Default: "tok_" and a
// lowercase ULID, such as "tok_01hf7yat0004hmasw9nf6yy093", from a
// generator that reads the manager's clock, so IDs sort by creation
// time. IDs must be unique; they are not secret. A nil function keeps
// the default.
func WithIDFunc(ids func() string) Option {
	return func(c *config) {
		if ids != nil {
			c.ids = ids
		}
	}
}

// WithCIDRLimits sets how broad a source restriction in
// [IssueInput.CIDRs] may be, as the minimum prefix lengths for IPv4 and
// IPv6. Defaults: [DefaultMinPrefixV4] and [DefaultMinPrefixV6].
// [NewManager] fails with [ErrInvalidOption] for lengths outside 0-32
// and 0-128.
func WithCIDRLimits(minV4, minV6 int) Option {
	return func(c *config) { c.minV4, c.minV6 = minV4, minV6 }
}

// WithAudit sets a hook called synchronously after every issue,
// authentication (accepted or rejected), revocation and failed touch.
// It receives no secrets. Keep it fast; it runs on the request path.
// Default: none.
func WithAudit(hook func(ctx context.Context, e Event)) Option {
	return func(c *config) { c.audit = hook }
}

// WithOwnerCheck sets a function that decides whether an owner may hold
// working tokens, for example that the user still exists and is not
// disabled. [Manager.Issue] returns its error wrapped; [Manager.Authenticate]
// and [Manager.ValidateID] refuse the token with [ErrInvalid] and pass the
// error to the audit hook. It is not called for tokens with an empty OwnerID. Default: none.
func WithOwnerCheck(check func(ctx context.Context, ownerID string) error) Option {
	return func(c *config) { c.ownerCheck = check }
}

// WithScopeCheck sets the rule that keeps a child token within its
// parent: [Manager.Issue] calls check with the parent record and the
// requested scope and returns its error wrapped in [ErrInvalidParent].
// Scope models differ between applications, so the manager cannot
// decide this itself. Without a scope check the manager fails closed: a
// child is only issued with a scope equal (by [reflect.DeepEqual]) to its
// parent's, and any other scope is refused with [ErrInvalidParent]. To
// allow children to take any scope, accept that explicitly with
// [WithAnyChildScope].
//
// S must be the manager's scope type, or [NewManager] fails with
// [ErrInvalidOption].
func WithScopeCheck[S any](check func(ctx context.Context, parent Record[S], scope S) error) Option {
	return func(c *config) { c.scopeCheck = check }
}

// WithAnyChildScope allows a child token to be issued with any scope,
// even a broader one than its parent's, when no [WithScopeCheck] is set.
// Use it only when the application decides scopes itself, for example
// because the scope is chosen by a trusted caller and never by the holder
// of the parent token. It has no effect when a scope check is set: the
// check decides. Default: off, so children must keep their parent's
// scope.
func WithAnyChildScope() Option {
	return func(c *config) { c.anyChildScope = true }
}

// EventType says what an [Event] reports.
type EventType int

// Event types.
const (
	// EventIssued: a token was issued.
	EventIssued EventType = iota + 1
	// EventAuthenticated: a token was accepted.
	EventAuthenticated
	// EventRejected: a token was refused; [Event.Reason] says why.
	EventRejected
	// EventRevoked: a token and its descendants were revoked.
	EventRevoked
	// EventTouchFailed: a token was accepted but writing its last use
	// failed; [Event.Err] holds the store error.
	EventTouchFailed
	// EventRenamed: a token was renamed; [Event.Name] is the new name.
	EventRenamed
	// EventExpiryChanged: a token's expiry was changed;
	// [Event.ExpiresAt] is the new expiry, zero for never.
	EventExpiryChanged
)

// String returns the event type in lowercase, such as "rejected".
func (t EventType) String() string {
	switch t {
	case EventIssued:
		return "issued"
	case EventAuthenticated:
		return "authenticated"
	case EventRejected:
		return "rejected"
	case EventRevoked:
		return "revoked"
	case EventTouchFailed:
		return "touch_failed"
	case EventRenamed:
		return "renamed"
	case EventExpiryChanged:
		return "expiry_changed"
	default:
		return "unknown"
	}
}

// Reason is why a token was rejected.
type Reason string

// Rejection reasons.
const (
	ReasonMalformed Reason = "malformed" // not the shape of the format
	ReasonUnknown   Reason = "unknown"   // no record has its digest
	ReasonRevoked   Reason = "revoked"   // the record is revoked
	ReasonExpired   Reason = "expired"   // the record has expired
	ReasonAddress   Reason = "address"   // source address outside its CIDRs
	ReasonOwner     Reason = "owner"     // the owner check refused it
)

// Event is what the audit hook receives (see [WithAudit]). It holds no
// raw tokens or digests.
type Event struct {
	// Type says what happened.
	Type EventType
	// Reason is set for [EventRejected].
	Reason Reason
	// At is the manager's time of the event.
	At time.Time
	// TokenID and OwnerID identify the token, when known. They are empty
	// for malformed and unknown tokens.
	TokenID string
	OwnerID string
	// Name is the new name for [EventRenamed].
	Name string
	// ExpiresAt is the new expiry for [EventExpiryChanged]; the zero time
	// means the token no longer expires.
	ExpiresAt time.Time
	// IP is the source address passed to [Manager.Authenticate], if any.
	IP netip.Addr
	// Err is the owner check's error for [ReasonOwner] and the store's
	// error for [EventTouchFailed]. It comes from application code and
	// may need care before it is logged.
	Err error
}
