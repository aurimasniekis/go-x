package token

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/ulid"
)

// IssueInput describes a token to issue with [Manager.Issue].
type IssueInput[S any] struct {
	// Name is a label for the owner, at most [MaxNameLen] bytes of UTF-8.
	Name string
	// OwnerID is who the token acts for. A child token inherits its
	// parent's owner when empty and must match it otherwise.
	OwnerID string
	// ParentID makes the token a child of an active token: it cannot
	// outlive the parent, works only from addresses the parent works
	// from, and is revoked with it.
	ParentID string
	// Scope is what the token grants. A child must keep its parent's scope
	// unless the manager has [WithScopeCheck] or [WithAnyChildScope].
	Scope S
	// CIDRs restricts the source addresses the token works from, in
	// canonical form and no broader than the manager's limits (see
	// [ParseCIDRs] and [WithCIDRLimits]). Empty means any address, or the
	// parent's CIDRs for a child.
	CIDRs []netip.Prefix
	// TTL is the token's lifetime, within the manager's bounds. Zero
	// means the default (see [WithDefaultTTL]) unless ExpiresAt is set.
	TTL time.Duration
	// NeverExpires issues a token without expiry. It needs
	// [WithNeverExpires], a zero TTL and a zero ExpiresAt.
	NeverExpires bool
	// ExpiresAt is when the token stops working, as an alternative to TTL;
	// setting both, or ExpiresAt with NeverExpires, is refused. Counted
	// from the manager's time at the call it must lie within the TTL bounds
	// (see [WithTTLBounds]), so a time in the past is refused, and so is
	// one the caller computed as its own "now" plus the minimum TTL, which
	// is slightly too soon by then. A child's ExpiresAt past its parent's
	// is refused, not cut back. Zero means unset.
	ExpiresAt time.Time
	// Purpose labels what the token is for, at most [MaxPurposeLen] bytes
	// of UTF-8. It is optional for [Manager.Issue] and required for
	// [Manager.IssuePurpose].
	Purpose string
}

// Manager issues, authenticates, lists and revokes tokens of one
// [Format], keeping their records in a [Store]. Create it with
// [NewManager]; there is no useful zero value. A Manager is immutable
// and safe for concurrent use if its store, hasher and hooks are.
type Manager[S any] struct {
	format        Format
	store         Store[S]
	hasher        Hasher
	now           func() time.Time
	ids           func() string
	minTTL        time.Duration
	maxTTL        time.Duration
	defTTL        time.Duration
	never         bool
	touchEvery    time.Duration
	minV4         int
	minV6         int
	audit         func(context.Context, Event)
	ownerCheck    func(context.Context, string) error
	scopeCheck    func(context.Context, Record[S], S) error
	anyChildScope bool
	legacy        []LegacyFormat
	previous      []previousFormat
}

// NewManager returns a Manager for tokens of format f stored in st. See
// the With* options for the defaults. It returns an error wrapping
// [ErrInvalidFormat] for the zero Format, [ErrPublicIDUnsupported] for a
// format from [NewPublicIDFormat] with a store that is not a
// [PublicIDStore], or [ErrInvalidOption] for a nil store or inconsistent
// options.
func NewManager[S any](f Format, st Store[S], opts ...Option) (*Manager[S], error) {
	if f.prefix == "" {
		return nil, ErrInvalidFormat
	}
	if st == nil {
		return nil, fmt.Errorf("%w: nil store", ErrInvalidOption)
	}
	if _, ok := st.(PublicIDStore[S]); f.publicID && !ok {
		return nil, ErrPublicIDUnsupported
	}
	c := config{
		hasher:     NewSHA256(f.prefix),
		now:        time.Now,
		minTTL:     DefaultMinTTL,
		maxTTL:     DefaultMaxTTL,
		defTTL:     DefaultTTL,
		touchEvery: DefaultTouchEvery,
		minV4:      DefaultMinPrefixV4,
		minV6:      DefaultMinPrefixV6,
	}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	for _, p := range c.previous {
		if p.format.prefix == "" {
			return nil, fmt.Errorf("%w: previous format is the zero Format", ErrInvalidOption)
		}
	}
	switch {
	case c.minTTL <= 0 || c.minTTL > c.maxTTL:
		return nil, fmt.Errorf("%w: TTL bounds %s to %s", ErrInvalidOption, c.minTTL, c.maxTTL)
	case c.defTTL < c.minTTL || c.defTTL > c.maxTTL:
		return nil, fmt.Errorf("%w: default TTL %s outside %s to %s", ErrInvalidOption, c.defTTL, c.minTTL, c.maxTTL)
	case c.minV4 < 0 || c.minV4 > 32 || c.minV6 < 0 || c.minV6 > 128:
		return nil, fmt.Errorf("%w: CIDR limits /%d and /%d", ErrInvalidOption, c.minV4, c.minV6)
	}
	m := &Manager[S]{
		format: f, store: st, hasher: c.hasher, now: c.now, ids: c.ids,
		minTTL: c.minTTL, maxTTL: c.maxTTL, defTTL: c.defTTL, never: c.never,
		touchEvery: c.touchEvery, minV4: c.minV4, minV6: c.minV6,
		audit: c.audit, ownerCheck: c.ownerCheck, anyChildScope: c.anyChildScope,
		legacy: c.legacy, previous: c.previous,
	}
	if c.scopeCheck != nil {
		check, ok := c.scopeCheck.(func(context.Context, Record[S], S) error)
		if !ok {
			return nil, fmt.Errorf("%w: scope check for %T, want scope type %T", ErrInvalidOption, c.scopeCheck, *new(S))
		}
		m.scopeCheck = check
	}
	if m.ids == nil {
		gen := ulid.NewGenerator(ulid.WithClock(m.now))
		m.ids = func() string {
			id, _ := gen.NewPrefixed("tok") // the prefix is valid: no error
			return id
		}
	}
	return m, nil
}

// Format returns the manager's token format.
func (m *Manager[S]) Format() Format { return m.format }

// clock returns the current time without a monotonic reading.
func (m *Manager[S]) clock() time.Time { return m.now().Round(0) }

// Issue creates a token, stores its record and digest, and returns the
// raw token and the record. The raw token is shown to its owner once;
// it cannot be recovered later.
//
// It returns an error wrapping [ErrInvalidName], [ErrInvalidCIDR],
// [ErrInvalidTTL] or [ErrInvalidParent] for input it refuses, the owner
// check's error, or a wrapped store error. With a format from
// [NewPublicIDFormat] the new public identifier can, very rarely, already
// be taken (40 random bits): the store then returns [ErrDuplicate] and
// Issue can be called again.
func (m *Manager[S]) Issue(ctx context.Context, in IssueInput[S]) (string, Record[S], error) {
	return m.issue(ctx, m.plainOps(), in, false)
}

// IssueTx is [Manager.Issue] running in the caller's transaction: every
// store read and write goes through q, so the token commits or rolls back
// with it. The audit event is emitted before the caller commits.
//
// It returns [ErrTxUnsupported] when the store does not implement
// [TxStore], and otherwise the errors of [Manager.Issue].
func (m *Manager[S]) IssueTx(ctx context.Context, q Querier, in IssueInput[S]) (string, Record[S], error) {
	o, err := m.txOps(q)
	if err != nil {
		return "", Record[S]{}, err
	}
	return m.issue(ctx, o, in, false)
}

// IssuePurpose creates a secretless token: a record that carries a
// [Record.Purpose] but no secret, so it has no raw value, no digest and no
// hint, and [Manager.Authenticate] can never accept it. Use it for
// internal grants that code looks up with [Manager.FindPurpose] and
// revokes like any token. in.Purpose is required; the other fields behave
// as in [Manager.Issue].
//
// It returns an error wrapping [ErrInvalidPurpose] for a missing or
// invalid purpose, and otherwise the errors of [Manager.Issue].
func (m *Manager[S]) IssuePurpose(ctx context.Context, in IssueInput[S]) (Record[S], error) {
	_, rec, err := m.issue(ctx, m.plainOps(), in, true)
	return rec, err
}

// IssuePurposeTx is [Manager.IssuePurpose] running in the caller's
// transaction, like [Manager.IssueTx]. It returns [ErrTxUnsupported] when
// the store does not implement [TxStore].
func (m *Manager[S]) IssuePurposeTx(ctx context.Context, q Querier, in IssueInput[S]) (Record[S], error) {
	o, err := m.txOps(q)
	if err != nil {
		return Record[S]{}, err
	}
	_, rec, err := m.issue(ctx, o, in, true)
	return rec, err
}

// FindPurpose returns the newest active token of this owner with this
// purpose, or an error wrapping [ErrNotFound] when there is none. An
// empty ownerID matches tokens of any owner.
//
// The manager re-checks purpose and owner on every listed record, so a
// store that ignores [Filter.Purpose] cannot make it return another
// token. Like [Manager.Authenticate] it skips records with a revoked or
// missing ancestor and, with [WithOwnerCheck], records whose owner is
// refused. Ordinary tokens may carry a purpose too, so the result can be a
// bearer token. "Newest" follows the store's List order (creation time,
// then ID); it needs sortable IDs when two tokens share a second.
func (m *Manager[S]) FindPurpose(ctx context.Context, ownerID, purpose string) (Record[S], error) {
	return m.findPurpose(ctx, m.plainOps(), ownerID, purpose)
}

// FindPurposeTx is [Manager.FindPurpose] reading through the caller's
// transaction, so it sees the transaction's uncommitted writes. It
// returns [ErrTxUnsupported] when the store does not implement [TxStore].
func (m *Manager[S]) FindPurposeTx(ctx context.Context, q Querier, ownerID, purpose string) (Record[S], error) {
	o, err := m.txOps(q)
	if err != nil {
		return Record[S]{}, err
	}
	return m.findPurpose(ctx, o, ownerID, purpose)
}

func (m *Manager[S]) findPurpose(ctx context.Context, o storeOps[S], ownerID, purpose string) (Record[S], error) {
	if purpose == "" {
		return Record[S]{}, fmt.Errorf("%w: empty purpose", ErrInvalidPurpose)
	}
	recs, err := o.list(ctx, Filter{OwnerID: ownerID, Purpose: purpose})
	if err != nil {
		return Record[S]{}, fmt.Errorf("token: find purpose: %w", err)
	}
	now := m.clock()
	for _, r := range slices.Backward(recs) {
		if r.Purpose != purpose || (ownerID != "" && r.OwnerID != ownerID) || !r.Active(now) {
			continue
		}
		if r.ParentID != "" {
			switch err := m.ancestorsActive(ctx, o, r.ParentID); {
			case errors.Is(err, ErrInvalidParent):
				continue
			case err != nil:
				return Record[S]{}, err
			}
		}
		if m.ownerCheck != nil && r.OwnerID != "" && m.ownerCheck(ctx, r.OwnerID) != nil {
			continue
		}
		return r, nil
	}
	return Record[S]{}, fmt.Errorf("%w: purpose %q", ErrNotFound, purpose)
}

var errEmptyDigest = errors.New("hasher returned an empty digest")

// storeOps is the set of store calls a manager operation makes, either
// plain or bound to a caller's transaction.
type storeOps[S any] struct {
	get    func(ctx context.Context, id string) (Record[S], error)
	insert func(ctx context.Context, r Record[S], digest []byte) error
	revoke func(ctx context.Context, id string, at time.Time) error
	list   func(ctx context.Context, f Filter) ([]Record[S], error)
	// update is nil when the store cannot update records.
	update func(ctx context.Context, id string, fn func(*Record[S]) error) error
}

func (m *Manager[S]) plainOps() storeOps[S] {
	o := storeOps[S]{get: m.store.Get, insert: m.store.Insert, revoke: m.store.Revoke, list: m.store.List}
	if u, ok := m.store.(Updater[S]); ok {
		o.update = u.Update
	}
	return o
}

func (m *Manager[S]) txOps(q Querier) (storeOps[S], error) {
	ts, ok := m.store.(TxStore[S])
	if !ok {
		return storeOps[S]{}, ErrTxUnsupported
	}
	o := storeOps[S]{
		get:    func(ctx context.Context, id string) (Record[S], error) { return ts.GetTx(ctx, q, id) },
		insert: func(ctx context.Context, r Record[S], d []byte) error { return ts.InsertTx(ctx, q, r, d) },
		revoke: func(ctx context.Context, id string, at time.Time) error { return ts.RevokeTx(ctx, q, id, at) },
		list:   func(ctx context.Context, f Filter) ([]Record[S], error) { return ts.ListTx(ctx, q, f) },
	}
	if tu, ok := m.store.(TxUpdater[S]); ok {
		o.update = func(ctx context.Context, id string, fn func(*Record[S]) error) error {
			return tu.UpdateTx(ctx, q, id, fn)
		}
	}
	return o, nil
}

// issue is the shared body of Issue and IssuePurpose.
func (m *Manager[S]) issue(ctx context.Context, o storeOps[S], in IssueInput[S], secretless bool) (string, Record[S], error) {
	now := m.clock()
	if len(in.Name) > MaxNameLen || !utf8.ValidString(in.Name) {
		return "", Record[S]{}, fmt.Errorf("%w: want at most %d bytes of UTF-8", ErrInvalidName, MaxNameLen)
	}
	if len(in.Purpose) > MaxPurposeLen || !utf8.ValidString(in.Purpose) || (secretless && in.Purpose == "") {
		return "", Record[S]{}, fmt.Errorf("%w: want 1 to %d bytes of UTF-8", ErrInvalidPurpose, MaxPurposeLen)
	}
	cidrs, err := m.checkCIDRs(in.CIDRs)
	if err != nil {
		return "", Record[S]{}, err
	}
	expires, err := m.expiry(now, in.TTL, in.NeverExpires, in.ExpiresAt.Round(0))
	if err != nil {
		return "", Record[S]{}, err
	}
	rec := Record[S]{
		Name: in.Name, OwnerID: in.OwnerID, ParentID: in.ParentID, Purpose: in.Purpose, Scope: in.Scope,
		CIDRs: cidrs, CreatedAt: now, ExpiresAt: expires,
	}
	if in.ParentID != "" {
		defaultTTL := in.TTL == 0 && !in.NeverExpires && in.ExpiresAt.IsZero()
		if err := m.underParent(ctx, o, now, &rec, defaultTTL); err != nil {
			return "", Record[S]{}, err
		}
	}
	if m.ownerCheck != nil && rec.OwnerID != "" {
		if err := m.ownerCheck(ctx, rec.OwnerID); err != nil {
			return "", Record[S]{}, fmt.Errorf("token: owner check: %w", err)
		}
	}
	var raw string
	var digest []byte
	if !secretless {
		var err error
		if raw, err = m.format.New(nil); err != nil {
			return "", Record[S]{}, err
		}
		if digest, err = m.hasher.Digest(raw); err != nil {
			return "", Record[S]{}, fmt.Errorf("token: digest: %w", err)
		}
		if len(digest) == 0 {
			return "", Record[S]{}, fmt.Errorf("token: digest: %w", errEmptyDigest)
		}
		rec.Hint = Hint(raw)
		if m.format.publicID {
			rec.PublicID = raw[len(m.format.prefix):][:PublicIDLen]
		}
	}
	rec.ID = m.ids()
	if err := o.insert(ctx, rec, digest); err != nil {
		return "", Record[S]{}, fmt.Errorf("token: insert: %w", err)
	}
	if rec.ParentID != "" {
		// The parent may have been revoked between the check above and the
		// insert, after its cascade ran. Either this read sees the
		// revocation or the cascade saw the new row.
		if err := m.ancestorsActive(ctx, o, rec.ParentID); err != nil {
			if rerr := o.revoke(context.WithoutCancel(ctx), rec.ID, now); rerr != nil && !errors.Is(rerr, ErrNotFound) {
				err = errors.Join(err, fmt.Errorf("token: revoke orphan: %w", rerr))
			}
			return "", Record[S]{}, err
		}
	}
	m.emit(ctx, Event{Type: EventIssued, At: now, TokenID: rec.ID, OwnerID: rec.OwnerID})
	return raw, rec, nil
}

// checkCIDRs validates requested restrictions and returns a sorted copy.
func (m *Manager[S]) checkCIDRs(in []netip.Prefix) ([]netip.Prefix, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(in))
	for _, p := range in {
		p = unmapPrefix(p)
		if err := checkPrefix(p, m.minV4, m.minV6); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalidCIDR, p, err)
		}
		out = append(out, p)
	}
	return normalizePrefixes(out), nil
}

// expiry returns the expiry time of a token issued now. A non-zero at is
// the requested expiry itself, held to the same bounds as a TTL.
func (m *Manager[S]) expiry(now time.Time, ttl time.Duration, never bool, at time.Time) (time.Time, error) {
	if !at.IsZero() {
		if ttl != 0 || never {
			return time.Time{}, fmt.Errorf("%w: ExpiresAt cannot be combined with a TTL or never expires", ErrInvalidTTL)
		}
		// Not ttl = at.Sub(now): a zero difference would mean the default.
		if d := at.Sub(now); d < m.minTTL || d > m.maxTTL {
			return time.Time{}, fmt.Errorf("%w: %s outside %s to %s", ErrInvalidTTL, d, m.minTTL, m.maxTTL)
		}
		return at, nil
	}
	switch {
	case never && !m.never:
		return time.Time{}, fmt.Errorf("%w: tokens that never expire are not allowed", ErrInvalidTTL)
	case never && ttl != 0:
		return time.Time{}, fmt.Errorf("%w: both a TTL and never expires", ErrInvalidTTL)
	case never:
		return time.Time{}, nil
	case ttl == 0:
		ttl = m.defTTL
	case ttl < m.minTTL || ttl > m.maxTTL:
		return time.Time{}, fmt.Errorf("%w: %s outside %s to %s", ErrInvalidTTL, ttl, m.minTTL, m.maxTTL)
	}
	return now.Add(ttl), nil
}

// underParent checks rec against its parent and inherits what it leaves
// empty.
//
// With clamp set (the caller asked for the default TTL) an expiry past
// the parent's is cut back to the parent's instead of refused. A clamped
// expiry can therefore be shorter than the manager's minimum TTL. Expiries
// are compared at whole seconds, so a child may outlive its parent by less
// than one second.
func (m *Manager[S]) underParent(ctx context.Context, o storeOps[S], now time.Time, rec *Record[S], clamp bool) error {
	parent, err := o.get(ctx, rec.ParentID)
	switch {
	case errors.Is(err, ErrNotFound):
		return fmt.Errorf("%w: parent %q not found", ErrInvalidParent, rec.ParentID)
	case err != nil:
		return fmt.Errorf("token: get parent: %w", err)
	case !parent.Active(now):
		return fmt.Errorf("%w: parent %q is revoked or expired", ErrInvalidParent, parent.ID)
	}
	if rec.OwnerID == "" {
		rec.OwnerID = parent.OwnerID
	} else if rec.OwnerID != parent.OwnerID {
		return fmt.Errorf("%w: owner differs from the parent's", ErrInvalidParent)
	}
	// Compare at whole seconds: stores may truncate the parent's expiry.
	if clamp && !parent.ExpiresAt.IsZero() && rec.ExpiresAt.Truncate(time.Second).After(parent.ExpiresAt.Truncate(time.Second)) {
		rec.ExpiresAt = parent.ExpiresAt
	}
	if !parent.ExpiresAt.IsZero() && (rec.ExpiresAt.IsZero() ||
		rec.ExpiresAt.Truncate(time.Second).After(parent.ExpiresAt.Truncate(time.Second))) {
		return fmt.Errorf("%w: would outlive its parent (expires %s)", ErrInvalidParent, parent.ExpiresAt.Format(time.RFC3339))
	}
	if len(parent.CIDRs) > 0 {
		if len(rec.CIDRs) == 0 {
			rec.CIDRs = slices.Clone(parent.CIDRs)
		}
		for _, p := range rec.CIDRs {
			if !coveredBy(p, parent.CIDRs) {
				return fmt.Errorf("%w: %s is outside the parent's CIDRs", ErrInvalidParent, p)
			}
		}
	}
	switch {
	case m.scopeCheck != nil:
		if err := m.scopeCheck(ctx, parent, rec.Scope); err != nil {
			return fmt.Errorf("%w: scope: %w", ErrInvalidParent, err)
		}
	case m.anyChildScope:
	case !reflect.DeepEqual(parent.Scope, rec.Scope):
		return fmt.Errorf("%w: scope differs from the parent's and no scope check is set (see WithScopeCheck, WithAnyChildScope)", ErrInvalidParent)
	}
	return nil
}

// maxDepth bounds the ancestor walk, which also stops a corrupt cycle.
const maxDepth = 256

// ancestorsActive checks that the token with this ID and all of its
// ancestors are not revoked. It returns an error wrapping
// [ErrInvalidParent] when one is revoked or missing, or a wrapped store
// error.
func (m *Manager[S]) ancestorsActive(ctx context.Context, o storeOps[S], id string) error {
	for range maxDepth {
		rec, err := o.get(ctx, id)
		switch {
		case errors.Is(err, ErrNotFound):
			return fmt.Errorf("%w: ancestor %q not found", ErrInvalidParent, id)
		case err != nil:
			return fmt.Errorf("token: get ancestor: %w", err)
		case rec.Revoked():
			return fmt.Errorf("%w: ancestor %q is revoked", ErrInvalidParent, id)
		case rec.ParentID == "":
			return nil
		}
		id = rec.ParentID
	}
	return fmt.Errorf("%w: ancestors nested deeper than %d", ErrInvalidParent, maxDepth)
}

// Authenticate looks up raw, a token of the manager's [Format] or of a
// format given with [WithPreviousFormat] or [WithLegacyFormat], checks that it is usable from ip
// right now and returns its record. ip may be the zero Addr when unknown; a token
// with CIDRs is then refused.
//
// Every refusal (malformed, unknown, revoked or with a revoked ancestor,
// expired, outside its CIDRs, refused by the owner check) returns exactly [ErrInvalid], the
// same unwrapped value, and the cause goes to the audit hook. A failure
// to look the token up (a store, hasher or legacy digest error) is
// returned wrapped
// instead, so that an outage is not mistaken for a bad credential;
// callers should answer it with a server error, not a 401.
//
// On success it records the use (see [WithTouchEvery]); a failure to do
// so is reported to the audit hook and does not fail the call. The
// returned record has the new LastUsedAt and LastUsedIP when they were
// written.
func (m *Manager[S]) Authenticate(ctx context.Context, raw string, ip netip.Addr) (Record[S], error) {
	now := m.clock()
	ip = ip.Unmap()
	digests, known, err := m.digests(raw)
	if err != nil {
		return Record[S]{}, fmt.Errorf("token: digest: %w", err)
	}
	if !known {
		return m.reject(ctx, Event{Reason: ReasonMalformed, At: now, IP: ip})
	}
	var (
		rec   Record[S]
		found bool
	)
	for _, d := range digests {
		if len(d) == 0 {
			continue // an empty digest would match secretless records
		}
		r, err := m.store.ByDigest(ctx, d)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return Record[S]{}, fmt.Errorf("token: look up: %w", err)
		}
		rec, found = r, true
		break
	}
	if !found {
		return m.reject(ctx, Event{Reason: ReasonUnknown, At: now, IP: ip})
	}
	ev := Event{At: now, TokenID: rec.ID, OwnerID: rec.OwnerID, IP: ip}
	ev.Reason, ev.Err, err = m.refusal(ctx, m.plainOps(), rec, now, rec.AllowsAddr(ip))
	if err != nil {
		return Record[S]{}, err
	}
	if ev.Reason != "" {
		return m.reject(ctx, ev)
	}
	m.touch(ctx, now, ip, &rec)
	ev.Type = EventAuthenticated
	m.emit(ctx, ev)
	return rec, nil
}

// ValidateID reports whether the token with this ID would still be
// accepted, for code that checked a token once and keeps acting on it, such
// as a long-lived stream rechecking its token. It returns the record when
// the token is not revoked, not expired, has no revoked or missing ancestor
// and its owner passes [WithOwnerCheck]: the checks [Manager.Authenticate]
// makes once it has found the record.
//
// It does not check [Record.CIDRs], having no address; use
// [Record.AllowsAddr] for that. Knowing an ID proves nothing about who
// asks, so pass only IDs the application got from a record it trusts. It
// also accepts records that [Manager.Authenticate] never can, such as the
// secretless ones of [Manager.IssuePurpose].
//
// It writes nothing to the store: no use is recorded and nothing is
// extended. Errors are those of [Manager.Authenticate]: every refusal,
// an unknown ID included, returns exactly [ErrInvalid] and reports an
// [EventRejected] with the cause to the audit hook; a store failure is
// returned wrapped instead. Success reports no event.
func (m *Manager[S]) ValidateID(ctx context.Context, id string) (Record[S], error) {
	rec, ev, err := m.validateID(ctx, m.plainOps(), id)
	if err != nil {
		return Record[S]{}, err
	}
	if ev.Reason != "" {
		return m.reject(ctx, ev)
	}
	return rec, nil
}

// ValidateIDTx is [Manager.ValidateID] in the caller's transaction: the
// record and its ancestors are read through q, so a revocation that committed
// before the transaction took its locks is seen. Use it to make a change only
// while the token that asks for it works. It does not lock the record: with a
// database that has concurrent writers, a revocation can commit before the
// change does.
//
// Unlike ValidateID it does not call the hook of [WithAudit] for a refused
// token: the hook could wait for the connection the transaction holds. Record
// the refusal after the transaction. The function of [WithOwnerCheck] does
// run, and must not write to the database or wait for that connection.
//
// It returns [ErrTxUnsupported] when the store does not implement [TxStore],
// and the errors of [Manager.ValidateID].
func (m *Manager[S]) ValidateIDTx(ctx context.Context, q Querier, id string) (Record[S], error) {
	o, err := m.txOps(q)
	if err != nil {
		return Record[S]{}, err
	}
	rec, ev, err := m.validateID(ctx, o, id)
	if err != nil {
		return Record[S]{}, err
	}
	if ev.Reason != "" {
		return Record[S]{}, ErrInvalid
	}
	return rec, nil
}

// validateID is the check of [Manager.ValidateID] and [Manager.ValidateIDTx].
// It reads through o and reports nothing: a refused token is an event with a
// non-empty Reason, for the caller to report or drop.
func (m *Manager[S]) validateID(ctx context.Context, o storeOps[S], id string) (Record[S], Event, error) {
	now := m.clock()
	rec, err := o.get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		// No TokenID: id is unverified and could be a raw token passed by
		// mistake.
		return Record[S]{}, Event{Reason: ReasonUnknown, At: now}, nil
	}
	if err != nil {
		return Record[S]{}, Event{}, fmt.Errorf("token: look up: %w", err)
	}
	ev := Event{At: now, TokenID: rec.ID, OwnerID: rec.OwnerID}
	ev.Reason, ev.Err, err = m.refusal(ctx, o, rec, now, true)
	if err != nil {
		return Record[S]{}, Event{}, err
	}
	return rec, ev, nil
}

// refusal is the check of a found record that [Manager.Authenticate],
// [Manager.ValidateID] and [Manager.ValidateIDTx] share; ancestors are read
// through o. A non-empty reason refuses the token, with
// cause holding the owner check's error; err is a failure to decide.
// addrAllowed is false when the caller's address is outside the record's
// CIDRs.
func (m *Manager[S]) refusal(ctx context.Context, o storeOps[S], rec Record[S], now time.Time, addrAllowed bool) (reason Reason, cause, err error) {
	switch {
	case rec.Revoked():
		return ReasonRevoked, nil, nil
	case rec.Expired(now):
		return ReasonExpired, nil, nil
	case !addrAllowed:
		return ReasonAddress, nil, nil
	}
	if rec.ParentID != "" {
		// Defense in depth: a child stored during a race with its
		// parent's revocation must not keep working.
		switch err := m.ancestorsActive(ctx, o, rec.ParentID); {
		case errors.Is(err, ErrInvalidParent):
			return ReasonRevoked, nil, nil
		case err != nil:
			return "", nil, err
		}
	}
	if m.ownerCheck != nil && rec.OwnerID != "" {
		if err := m.ownerCheck(ctx, rec.OwnerID); err != nil {
			return ReasonOwner, err, nil
		}
	}
	return "", nil, nil
}

// reject reports a refused token and returns ErrInvalid.
func (m *Manager[S]) reject(ctx context.Context, ev Event) (Record[S], error) {
	ev.Type = EventRejected
	m.emit(ctx, ev)
	return Record[S]{}, ErrInvalid
}

// touch writes the last use of rec when the interval has passed.
func (m *Manager[S]) touch(ctx context.Context, now time.Time, ip netip.Addr, rec *Record[S]) {
	if !rec.LastUsedAt.IsZero() && now.Sub(rec.LastUsedAt) <= m.touchEvery {
		return
	}
	if err := m.store.Touch(ctx, rec.ID, now, ip, now.Add(-m.touchEvery)); err != nil {
		m.emit(ctx, Event{Type: EventTouchFailed, At: now, TokenID: rec.ID, OwnerID: rec.OwnerID, IP: ip, Err: err})
		return
	}
	rec.LastUsedAt, rec.LastUsedIP = now, ip
}

// Get returns the record with this ID, revoked or not, or an error
// wrapping [ErrNotFound]. Check that the caller may see it (for example
// that it owns it) before showing or revoking it.
func (m *Manager[S]) Get(ctx context.Context, id string) (Record[S], error) {
	rec, err := m.store.Get(ctx, id)
	if err != nil {
		return Record[S]{}, fmt.Errorf("token: get %q: %w", id, err)
	}
	return rec, nil
}

// FindByPublicID returns the record of the token with this public
// identifier (see [NewPublicIDFormat]), revoked, expired or not, without
// needing the token. It proves nothing about who asks: use
// [Manager.Authenticate] for that, and check that the caller may see the
// record before showing or revoking it.
//
// It returns an error wrapping [ErrNotFound] when no record has the
// identifier, [ErrPublicIDUnsupported] when the store does not implement
// [PublicIDStore], or a wrapped store error. The error never contains
// publicID, in case a whole token was passed by mistake.
func (m *Manager[S]) FindByPublicID(ctx context.Context, publicID string) (Record[S], error) {
	st, ok := m.store.(PublicIDStore[S])
	if !ok {
		return Record[S]{}, ErrPublicIDUnsupported
	}
	if publicID == "" {
		return Record[S]{}, fmt.Errorf("token: find by public id: %w", ErrNotFound)
	}
	rec, err := st.ByPublicID(ctx, publicID)
	if err != nil {
		return Record[S]{}, fmt.Errorf("token: find by public id: %w", err)
	}
	if rec.PublicID != publicID {
		return Record[S]{}, fmt.Errorf("token: find by public id: %w", ErrNotFound)
	}
	return rec, nil
}

// List returns the records f selects, oldest first. Expired records are
// included; use [Record.Active] to tell them apart.
func (m *Manager[S]) List(ctx context.Context, f Filter) ([]Record[S], error) {
	recs, err := m.store.List(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("token: list: %w", err)
	}
	return recs, nil
}

// Revoke revokes the token with this ID and all of its descendants.
// Revoking a revoked token again is not an error; use
// [Manager.RevokeReport] to learn whether a call ended anything. It returns
// an error wrapping [ErrNotFound] for an unknown ID, or a wrapped store
// error. The manager does not check who asks: do that first, with [Manager.Get].
func (m *Manager[S]) Revoke(ctx context.Context, id string) error {
	return m.revoke(ctx, m.plainOps(), id)
}

// RevokeTx is [Manager.Revoke] running in the caller's transaction: the
// revocation commits or rolls back with it. The audit event is emitted
// before the caller commits. It returns [ErrTxUnsupported] when the store
// does not implement [TxStore], and otherwise the errors of
// [Manager.Revoke].
func (m *Manager[S]) RevokeTx(ctx context.Context, q Querier, id string) error {
	o, err := m.txOps(q)
	if err != nil {
		return err
	}
	return m.revoke(ctx, o, id)
}

func (m *Manager[S]) revoke(ctx context.Context, o storeOps[S], id string) error {
	now := m.clock()
	if err := o.revoke(ctx, id, now); err != nil {
		return fmt.Errorf("token: revoke %q: %w", id, err)
	}
	m.emit(ctx, Event{Type: EventRevoked, At: now, TokenID: id})
	return nil
}

// RevokeReport is [Manager.Revoke] that also reports whether the call ended
// anything: true when it revoked the token or at least one of its
// descendants, false when all of them were revoked already. An expired token
// that was never revoked counts as ended by the call; compare
// [Record.Expired] (from [Manager.Get]) if that matters. The store decides
// atomically, so of concurrent calls for one token only one gets true,
// unless a descendant is added between them.
//
// It returns [ErrRevokeReportUnsupported], revoking nothing, when the store
// does not implement [RevokeReporter], and otherwise the errors of
// [Manager.Revoke]. It emits [EventRevoked] like Revoke, whatever it
// reports.
func (m *Manager[S]) RevokeReport(ctx context.Context, id string) (bool, error) {
	st, ok := m.store.(RevokeReporter[S])
	if !ok {
		return false, ErrRevokeReportUnsupported
	}
	return m.revokeReport(ctx, id, st.RevokeReport)
}

// RevokeReportTx is [Manager.RevokeReport] running in the caller's
// transaction, like [Manager.RevokeTx]; what it reports holds only if the
// transaction commits. It returns [ErrTxUnsupported] when the store does not
// implement [TxStore] and [ErrRevokeReportUnsupported] when it does not
// implement [TxRevokeReporter].
func (m *Manager[S]) RevokeReportTx(ctx context.Context, q Querier, id string) (bool, error) {
	if _, ok := m.store.(TxStore[S]); !ok {
		return false, ErrTxUnsupported
	}
	st, ok := m.store.(TxRevokeReporter[S])
	if !ok {
		return false, ErrRevokeReportUnsupported
	}
	return m.revokeReport(ctx, id, func(ctx context.Context, id string, at time.Time) (bool, error) {
		return st.RevokeReportTx(ctx, q, id, at)
	})
}

func (m *Manager[S]) revokeReport(ctx context.Context, id string,
	revoke func(context.Context, string, time.Time) (bool, error),
) (bool, error) {
	now := m.clock()
	ended, err := revoke(ctx, id, now)
	if err != nil {
		return false, fmt.Errorf("token: revoke %q: %w", id, err)
	}
	m.emit(ctx, Event{Type: EventRevoked, At: now, TokenID: id})
	return ended, nil
}

// RevokeOwner revokes every token of the owner ownerID, child tokens
// included, and returns how many it newly revoked: tokens revoked before
// are not counted, so a second call returns 0. Expired and secretless
// tokens count like any other. Other owners' tokens are left alone. It
// emits one [EventRevoked] per counted token. The manager does not check
// who asks: do that first.
//
// It is made of one [Store.List] and one [Store.Revoke] per listed token,
// so it is not atomic: a token issued for the owner while it runs may
// survive, and concurrent calls can each count the same token. Use
// [Manager.RevokeOwnerTx] where that matters, or stop issuance for the
// owner first (see [WithOwnerCheck]).
//
// It returns an error wrapping [ErrInvalidOwner] for an empty ownerID, or a
// wrapped store error. After a store error the count holds the tokens
// handled before it, which stay revoked; call again to finish.
func (m *Manager[S]) RevokeOwner(ctx context.Context, ownerID string) (int64, error) {
	return m.revokeOwner(ctx, m.plainOps(), ownerID)
}

// RevokeOwnerTx is [Manager.RevokeOwner] running in the caller's
// transaction: the revocations commit or roll back with it, and the count
// and the audit events, emitted before the caller commits, hold only if it
// commits. Whether a token issued or revoked by a concurrent transaction is
// seen depends on the isolation level; use a serializable one where that
// matters. After an error, roll the transaction back.
//
// It returns [ErrTxUnsupported] when the store does not implement
// [TxStore], and otherwise the errors of [Manager.RevokeOwner].
func (m *Manager[S]) RevokeOwnerTx(ctx context.Context, q Querier, ownerID string) (int64, error) {
	o, err := m.txOps(q)
	if err != nil {
		return 0, err
	}
	return m.revokeOwner(ctx, o, ownerID)
}

func (m *Manager[S]) revokeOwner(ctx context.Context, o storeOps[S], ownerID string) (int64, error) {
	// An empty Filter.OwnerID selects every owner.
	if ownerID == "" {
		return 0, fmt.Errorf("%w: empty owner", ErrInvalidOwner)
	}
	recs, err := o.list(ctx, Filter{OwnerID: ownerID})
	if err != nil {
		return 0, fmt.Errorf("token: revoke owner: %w", err)
	}
	// A child has its parent's owner, so the list holds the whole trees.
	// Each token is revoked by its own call, oldest first, which ends
	// parents before children.
	now := m.clock()
	var n int64
	for _, r := range recs {
		if r.OwnerID != ownerID || r.Revoked() {
			continue // a store that ignores the filter must not widen the call
		}
		switch err := o.revoke(ctx, r.ID, now); {
		case errors.Is(err, ErrNotFound):
			continue // removed since the list
		case err != nil:
			return n, fmt.Errorf("token: revoke owner: revoke %q: %w", r.ID, err)
		}
		n++
		m.emit(ctx, Event{Type: EventRevoked, At: now, TokenID: r.ID, OwnerID: ownerID})
	}
	return n, nil
}

// Rename changes the name of the token with this ID. The name is checked
// like [IssueInput.Name]; an empty name clears it. Revoked tokens cannot
// be renamed.
//
// It returns an error wrapping [ErrInvalidName] for a bad name,
// [ErrNotFound] for an unknown or revoked token, [ErrUpdateUnsupported]
// when the store does not implement [Updater], or a wrapped store error.
// On success it emits [EventRenamed]. The manager does not check who
// asks: do that first, with [Manager.Get].
func (m *Manager[S]) Rename(ctx context.Context, id, name string) error {
	return m.rename(ctx, m.plainOps(), id, name)
}

// RenameTx is [Manager.Rename] running in the caller's transaction. It
// returns [ErrTxUnsupported] when the store does not implement [TxStore],
// [ErrUpdateUnsupported] when it does not implement [TxUpdater], and
// otherwise the errors of [Manager.Rename]. The audit event is emitted
// before the caller commits.
func (m *Manager[S]) RenameTx(ctx context.Context, q Querier, id, name string) error {
	o, err := m.txOps(q)
	if err != nil {
		return err
	}
	return m.rename(ctx, o, id, name)
}

func (m *Manager[S]) rename(ctx context.Context, o storeOps[S], id, name string) error {
	if len(name) > MaxNameLen || !utf8.ValidString(name) {
		return fmt.Errorf("%w: want at most %d bytes of UTF-8", ErrInvalidName, MaxNameLen)
	}
	if o.update == nil {
		return ErrUpdateUnsupported
	}
	var owner string
	err := o.update(ctx, id, func(r *Record[S]) error {
		if r.Revoked() {
			return fmt.Errorf("%w: token %q is revoked", ErrNotFound, id)
		}
		owner, r.Name = r.OwnerID, name
		return nil
	})
	if err != nil {
		return fmt.Errorf("token: rename %q: %w", id, err)
	}
	m.emit(ctx, Event{Type: EventRenamed, At: m.clock(), TokenID: id, OwnerID: owner, Name: name})
	return nil
}

// SetExpiry changes when the token with this ID stops working, without
// re-issuing it. A non-zero expiresAt must lie within the manager's TTL
// bounds counted from now (see [WithTTLBounds]), so it can extend or
// shorten the lifetime and can revive an expired token. The zero time
// means the token never expires and needs [WithNeverExpires]. A child
// token cannot be set to outlive its parent, and a token cannot be
// shortened below an active child's expiry: shorten the children first.
// Revoked tokens cannot be changed.
//
// It returns an error wrapping [ErrInvalidTTL] for an expiry outside the
// bounds, a "never" the manager does not allow, or one that would leave an
// active child outliving the token; [ErrInvalidParent] for an expiry past
// the parent's; [ErrNotFound] for an unknown or revoked token;
// [ErrUpdateUnsupported] when the store does not implement [Updater]; or
// a wrapped store error. On success it emits [EventExpiryChanged]. The
// manager does not check who asks: do that first, with [Manager.Get].
//
// The parent and child checks read other records before the update, so a
// child issued at the same moment can escape them; use the Tx variant in a
// serializable transaction where that matters.
func (m *Manager[S]) SetExpiry(ctx context.Context, id string, expiresAt time.Time) error {
	return m.setExpiry(ctx, m.plainOps(), id, expiresAt)
}

// SetExpiryTx is [Manager.SetExpiry] running in the caller's transaction,
// like [Manager.RenameTx].
func (m *Manager[S]) SetExpiryTx(ctx context.Context, q Querier, id string, expiresAt time.Time) error {
	o, err := m.txOps(q)
	if err != nil {
		return err
	}
	return m.setExpiry(ctx, o, id, expiresAt)
}

func (m *Manager[S]) setExpiry(ctx context.Context, o storeOps[S], id string, expiresAt time.Time) error {
	if o.update == nil {
		return ErrUpdateUnsupported
	}
	now := m.clock()
	expiresAt = expiresAt.Round(0)
	switch ttl := expiresAt.Sub(now); {
	case expiresAt.IsZero():
		if !m.never {
			return fmt.Errorf("%w: tokens that never expire are not allowed", ErrInvalidTTL)
		}
	case ttl < m.minTTL || ttl > m.maxTTL:
		return fmt.Errorf("%w: %s outside %s to %s", ErrInvalidTTL, ttl, m.minTTL, m.maxTTL)
	}
	rec, err := o.get(ctx, id)
	if err != nil {
		return fmt.Errorf("token: set expiry %q: %w", id, err)
	}
	if rec.Revoked() {
		return fmt.Errorf("token: set expiry %q: %w: token is revoked", id, ErrNotFound)
	}
	if err := m.expiryFits(ctx, o, now, rec, expiresAt); err != nil {
		return err
	}
	err = o.update(ctx, id, func(r *Record[S]) error {
		if r.Revoked() {
			return fmt.Errorf("%w: token %q is revoked", ErrNotFound, id)
		}
		r.ExpiresAt = expiresAt
		return nil
	})
	if err != nil {
		return fmt.Errorf("token: set expiry %q: %w", id, err)
	}
	m.emit(ctx, Event{Type: EventExpiryChanged, At: now, TokenID: id, OwnerID: rec.OwnerID, ExpiresAt: expiresAt})
	return nil
}

// expiryFits checks a new expiry of rec against its parent and its
// active children. Expiries are compared at whole seconds, like
// [Manager.underParent].
func (m *Manager[S]) expiryFits(ctx context.Context, o storeOps[S], now time.Time, rec Record[S], expiresAt time.Time) error {
	if rec.ParentID != "" {
		parent, err := o.get(ctx, rec.ParentID)
		switch {
		case errors.Is(err, ErrNotFound):
			return fmt.Errorf("%w: parent %q not found", ErrInvalidParent, rec.ParentID)
		case err != nil:
			return fmt.Errorf("token: get parent: %w", err)
		}
		if !parent.ExpiresAt.IsZero() && (expiresAt.IsZero() ||
			expiresAt.Truncate(time.Second).After(parent.ExpiresAt.Truncate(time.Second))) {
			return fmt.Errorf("%w: would outlive its parent (expires %s)", ErrInvalidParent, parent.ExpiresAt.Format(time.RFC3339))
		}
	}
	if expiresAt.IsZero() {
		return nil
	}
	children, err := o.list(ctx, Filter{ParentID: rec.ID})
	if err != nil {
		return fmt.Errorf("token: list children: %w", err)
	}
	for _, c := range children {
		if c.ParentID != rec.ID || !c.Active(now) {
			continue
		}
		if c.ExpiresAt.IsZero() || c.ExpiresAt.Truncate(time.Second).After(expiresAt.Truncate(time.Second)) {
			return fmt.Errorf("%w: child %q would outlive it", ErrInvalidTTL, c.ID)
		}
	}
	return nil
}

// emit calls the audit hook, if any.
func (m *Manager[S]) emit(ctx context.Context, ev Event) {
	if m.audit != nil {
		m.audit(ctx, ev)
	}
}
