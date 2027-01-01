package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/token"
)

// Lease is a live workload: it ends at ExpiresAt unless renewed.
type Lease struct {
	// ID identifies the lease. It is not secret.
	ID string
	// Claims are a copy of the claims of the enrollment.
	Claims    Claims
	ExpiresAt time.Time
	// CreatedAt is when the workload enrolled.
	CreatedAt time.Time
}

// Enrollment is a pending right to obtain one lease.
type Enrollment struct {
	// ID identifies the enrollment. It is not secret.
	ID        string
	Claims    Claims
	CreatedAt time.Time
	ExpiresAt time.Time
	// CIDRs are the source addresses the enrollment token and its lease work
	// from; empty means any.
	CIDRs []netip.Prefix
}

// EnrollmentInput describes an enrollment for [Manager.CreateEnrollment].
type EnrollmentInput struct {
	// Claims become the claims of the lease.
	Claims Claims
	// TTL is how long the enrollment token works, from [MinTTL] to the
	// manager's enrollment lifetime. Zero means that lifetime.
	TTL time.Duration
	// CIDRs restricts the source addresses of both the enrollment token and
	// the lease it becomes, in canonical form and no broader than the limits of
	// [token.DefaultMinPrefixV4] and [token.DefaultMinPrefixV6]. Empty means
	// any address.
	CIDRs []netip.Prefix
}

// The purpose of a record keeps the two kinds of token apart even when both
// stores are the same table, and from any other token in that table.
const (
	purposeEnrollment = "workload.enrollment"
	purposeLease      = "workload.lease"
)

// cleanupTimeout bounds each piece of work that must finish although the caller
// left: revoking enrollments, revoking leases, undoing a refused issue and the
// revocation hook.
const cleanupTimeout = 10 * time.Second

// writeTimeout bounds each write of a revocation of many records, inside
// cleanupTimeout, so that one hung record does not keep the others alive.
const writeTimeout = 2 * time.Second

// maxClockSkew is how far in the future of this server's clock a record may say
// it was created.
const maxClockSkew = time.Minute

// errClock stops a call when the clock returns a time at or before the Unix
// epoch, which a store may keep as "not revoked".
var errClock = errors.New("identity: clock returned a time at or before the Unix epoch")

// errRefused stops a lease update that must not happen.
var errRefused = errors.New("identity: lease refused")

// Manager issues and checks enrollments and leases. Create it with [New]. It
// is safe for concurrent use.
type Manager struct {
	c           config
	enrollments *token.Manager[Claims]
	leases      *token.Manager[Claims]
	leaseStore  token.Updater[Claims]
	losses      atomic.Uint64
	// badClock counts the unusable readings among those auth/token takes of
	// the clock itself. See watchClock.
	badClock atomic.Uint64
}

// New returns a Manager that keeps enrollments in the first store and leases in
// the second. They may be the same store.
//
// A lease has no audience: give each trust domain its own store or table. Token
// prefixes keep [Manager.Authenticate] apart, but [Manager.Validate],
// [Manager.List] and the revocations act on every workload record in the store,
// and with one prefix each manager accepts the other's tokens. Services that
// share one must put an audience in [Claims.Attributes] and check it
// themselves.
//
// The enrollment store must implement [token.RevokeReporter], which makes an
// enrollment single use, and the lease store [token.Updater], which makes
// renewal atomic. [token.MemoryStore] and the token store of auth/sqlstore
// implement both. New returns an error wrapping [ErrInvalidOption] otherwise,
// and for a nil store or option or an option it cannot apply.
func New(enrollments, leases token.Store[Claims], opts ...Option) (*Manager, error) {
	m := &Manager{c: config{
		enrollmentTTL: DefaultEnrollmentTTL,
		leaseTTL:      DefaultLeaseTTL,
		maxLifetime:   DefaultMaxLifetime,
		prefix:        DefaultTokenPrefix,
		now:           time.Now,
		bestEffort:    map[Action]bool{},
		logger:        slog.New(slog.DiscardHandler),
	}}
	for _, o := range opts {
		if o == nil {
			return nil, fmt.Errorf("%w: nil option", ErrInvalidOption)
		}
		if err := o(&m.c); err != nil {
			return nil, err
		}
	}
	if m.c.leaseTTL > m.c.maxLifetime {
		return nil, fmt.Errorf("%w: lease lifetime %s is longer than the maximum lifetime %s",
			ErrInvalidOption, m.c.leaseTTL, m.c.maxLifetime)
	}
	if enrollments == nil || leases == nil {
		return nil, fmt.Errorf("%w: nil store", ErrInvalidOption)
	}
	if _, ok := enrollments.(token.RevokeReporter[Claims]); !ok {
		return nil, fmt.Errorf("%w: enrollment store: %w", ErrInvalidOption, token.ErrRevokeReportUnsupported)
	}
	up, ok := leases.(token.Updater[Claims])
	if !ok {
		return nil, fmt.Errorf("%w: lease store: %w", ErrInvalidOption, token.ErrUpdateUnsupported)
	}
	m.leaseStore = up
	var err error
	if m.enrollments, err = m.tokens("enroll", enrollments, m.c.enrollmentTTL); err != nil {
		return nil, err
	}
	if m.leases, err = m.tokens("lease", leases, m.c.leaseTTL); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) tokens(kind string, st token.Store[Claims], ttl time.Duration) (*token.Manager[Claims], error) {
	f, err := token.NewFormat(m.c.prefix, kind)
	if err != nil {
		return nil, fmt.Errorf("%w: token prefix: %w", ErrInvalidOption, err)
	}
	tm, err := token.NewManager(f, st,
		token.WithClock(m.tokenClock),
		token.WithHasher(m.c.hasher), // nil keeps the default
		token.WithTTLBounds(MinTTL, MaxTTL),
		token.WithDefaultTTL(ttl),
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	return tm, nil
}

// CreateEnrollment creates an enrollment and returns its token, which is shown
// only here: hand it to the workload over a channel only it can read. The token
// enrolls once. Call it only for an administrator or a trusted orchestrator:
// the caller decides the claims.
//
// The audit record holds the parent, the CIDRs, the attribute keys and a
// digest of the claims, never the attribute values.
//
// It returns an error wrapping [ErrInvalidClaims], [ErrInvalidTTL],
// [token.ErrInvalidCIDR] or [ErrAudit], or a wrapped store error.
func (m *Manager) CreateEnrollment(ctx context.Context, in EnrollmentInput) (string, Enrollment, error) {
	claims := in.Claims.clone()
	if err := claims.validate(); err != nil {
		return "", Enrollment{}, err
	}
	ttl := in.TTL
	if ttl == 0 {
		ttl = m.c.enrollmentTTL
	}
	if ttl < MinTTL || ttl > m.c.enrollmentTTL {
		return "", Enrollment{}, fmt.Errorf("%w: %s outside %s to %s", ErrInvalidTTL, ttl, MinTTL, m.c.enrollmentTTL)
	}
	if len(in.CIDRs) > MaxCIDRs {
		return "", Enrollment{}, fmt.Errorf("%w: more than %d", token.ErrInvalidCIDR, MaxCIDRs)
	}
	if _, err := m.now(); err != nil {
		return "", Enrollment{}, fmt.Errorf("identity: create enrollment: %w", err)
	}
	clockErr := m.watchClock()
	raw, rec, err := m.enrollments.Issue(ctx, token.IssueInput[Claims]{
		OwnerID: ownerOf(claims.Tenant, claims.WorkloadID),
		Purpose: purposeEnrollment,
		Scope:   claims,
		CIDRs:   in.CIDRs,
		TTL:     ttl,
	})
	if err != nil {
		return "", Enrollment{}, fmt.Errorf("identity: create enrollment: %w", err)
	}
	if err := clockErr(); err != nil {
		m.discard(ctx, m.enrollments, rec.ID)
		return "", Enrollment{}, fmt.Errorf("identity: create enrollment: %w", err)
	}
	ev := event(ActionCreateEnrollment, claims.Tenant, claims.WorkloadID)
	ev.Details["enrollment_id"] = rec.ID
	ev.Details["expires_at"] = rec.ExpiresAt.UTC()
	grantDetails(ev.Details, claims, rec.CIDRs)
	if err := m.record(ctx, ev); err != nil {
		m.discard(ctx, m.enrollments, rec.ID)
		return "", Enrollment{}, err
	}
	return raw, enrollmentOf(rec), nil
}

// Enroll exchanges an enrollment token, presented from ip, for a lease and its
// token. ip may be the zero Addr when unknown; a token with CIDRs is then
// refused. Of any number of calls with one token at most one succeeds.
//
// A workload that loses the response cannot enroll again: create a new
// enrollment. The same holds after an error other than [ErrInvalid], because
// the token may already be used.
//
// It returns [ErrInvalid], an error wrapping [ErrAudit], or a wrapped store
// error.
func (m *Manager) Enroll(ctx context.Context, enrollment string, ip netip.Addr) (string, Lease, error) {
	rec, err := m.authenticate(ctx, m.enrollments, purposeEnrollment, enrollment, ip)
	if err != nil {
		return "", Lease{}, err
	}
	claims := rec.Scope
	// The lease is stored first and the enrollment used second. Revoke ends
	// enrollments before leases, so either this call finds its enrollment
	// already revoked, or Revoke finds the lease. The lease is not a child of
	// the enrollment: using the enrollment revokes it.
	clockErr := m.watchClock()
	raw, lease, err := m.leases.Issue(ctx, token.IssueInput[Claims]{
		OwnerID: ownerOf(claims.Tenant, claims.WorkloadID),
		Purpose: purposeLease,
		Scope:   claims,
		CIDRs:   rec.CIDRs,
		TTL:     m.c.leaseTTL,
	})
	if err != nil {
		return "", Lease{}, fmt.Errorf("identity: enroll: issue lease: %w", err)
	}
	if err := clockErr(); err != nil {
		m.discard(ctx, m.leases, lease.ID)
		return "", Lease{}, fmt.Errorf("identity: enroll: issue lease: %w", err)
	}
	won, err := m.enrollments.RevokeReport(ctx, rec.ID)
	if err == nil {
		// The store may not have kept the use: the token would work again.
		err = clockErr()
	}
	if err != nil || !won {
		m.discard(ctx, m.leases, lease.ID)
		if err != nil {
			return "", Lease{}, fmt.Errorf("identity: enroll: use enrollment: %w", err)
		}
		return "", Lease{}, ErrInvalid
	}
	ev := workloadEvent(ActionEnroll, lease)
	ev.Details["enrollment_id"] = rec.ID
	if err := m.record(ctx, ev); err != nil {
		m.discard(ctx, m.leases, lease.ID)
		return "", Lease{}, err
	}
	return raw, leaseOf(lease), nil
}

// Authenticate returns the lease of a lease token presented from ip. ip may be
// the zero Addr when unknown; a lease with CIDRs is then refused. It records
// the last use, and does not extend the lease.
//
// Expiry is judged by this server's clock. A record created more than a minute
// in its future is refused.
//
// It returns [ErrInvalid], or a wrapped store error, which a server should
// answer as its own failure and not as a bad credential.
func (m *Manager) Authenticate(ctx context.Context, lease string, ip netip.Addr) (Lease, error) {
	rec, err := m.authenticate(ctx, m.leases, purposeLease, lease, ip)
	if err != nil {
		return Lease{}, err
	}
	return leaseOf(rec), nil
}

// Validate returns the lease with this ID if it still works, for rechecking
// something that was authenticated earlier, such as an open connection. It does
// not check CIDRs and records nothing. An ID proves nothing about who asks:
// pass only IDs taken from a [Lease].
//
// It returns [ErrInvalid], or an error that matches the store's with
// [errors.Is] but leaves out its message, which may quote leaseID.
func (m *Manager) Validate(ctx context.Context, leaseID string) (Lease, error) {
	now, err := m.now()
	if err != nil {
		return Lease{}, fmt.Errorf("identity: validate: %w", err)
	}
	clockErr := m.watchClock()
	rec, err := m.leases.ValidateID(ctx, leaseID)
	if err := clockErr(); err != nil {
		return Lease{}, fmt.Errorf("identity: validate: %w", err)
	}
	switch {
	case errors.Is(err, token.ErrInvalid):
		return Lease{}, ErrInvalid
	case err != nil:
		return Lease{}, &lookupError{op: "validate", err: err}
	case !usable(rec, purposeLease) || ahead(rec, now):
		return Lease{}, ErrInvalid
	}
	return leaseOf(rec), nil
}

// Renew moves the expiry of a lease to now plus the lease lifetime, but not
// past the maximum lifetime counted from enrollment; once there, Renew succeeds
// without extending it. The token stays the same. A revoked or expired lease
// cannot be renewed: both are checked again in the same atomic store update
// that moves the expiry.
//
// A required audit record is written before the expiry moves, so a record can
// exist for a renewal that then failed.
//
// It returns [ErrInvalid], an error wrapping [ErrAudit], or a wrapped store
// error.
func (m *Manager) Renew(ctx context.Context, lease string, ip netip.Addr) (Lease, error) {
	rec, err := m.authenticate(ctx, m.leases, purposeLease, lease, ip)
	if err != nil {
		return Lease{}, err
	}
	bestEffort := m.c.bestEffort[ActionRenew]
	if !bestEffort {
		if err := m.record(ctx, workloadEvent(ActionRenew, rec)); err != nil {
			return Lease{}, err
		}
	}
	var renewed token.Record[Claims]
	err = m.leaseStore.Update(ctx, rec.ID, func(r *token.Record[Claims]) error {
		now, err := m.now()
		if err != nil {
			return err
		}
		if !r.Active(now) || ahead(*r, now) {
			return errRefused
		}
		expires := now.Add(m.c.leaseTTL)
		if last := r.CreatedAt.Add(m.c.maxLifetime); expires.After(last) {
			expires = last
		}
		if !expires.After(now) {
			return errRefused
		}
		r.ExpiresAt = expires
		renewed = *r
		return nil
	})
	switch {
	case errors.Is(err, errRefused), errors.Is(err, token.ErrNotFound):
		return Lease{}, ErrInvalid
	case err != nil:
		return Lease{}, fmt.Errorf("identity: renew: %w", err)
	}
	if bestEffort {
		// A best-effort record cannot fail the call.
		_ = m.record(ctx, workloadEvent(ActionRenew, renewed))
	}
	return leaseOf(renewed), nil
}

// Revoke ends every lease and unused enrollment of a workload in a tenant. It
// is not an error when there is none. It does not follow [Claims.Parent], and
// does not block the workload from enrolling again with an enrollment created
// later; one created while Revoke runs may survive it.
//
// Once started it finishes even if ctx ends. Revoking the enrollments and
// revoking the leases get 10 seconds each, one after the other, so with stores
// that honor their context it returns within about 20 seconds plus the time of
// the hook and the audit write. Working tokens are revoked before expired ones.
// Each write gets 2 seconds of those 10, so one that hangs does not stop the
// rest; five or more that hang use them all up, and what follows them is not
// written, on this call or, if they hang again, on the next. The error says
// how many were left. After an error some tokens may still work: call it again.
//
// It returns an error wrapping [ErrInvalidClaims], or a wrapped context, clock
// or store error. Unless ctx had ended or the claims were invalid, the
// [Revocation] is also given to the [WithOnRevoke] hook.
func (m *Manager) Revoke(ctx context.Context, tenant, workloadID string) (Revocation, error) {
	if err := checkKey(tenant, workloadID); err != nil {
		return Revocation{}, err
	}
	if err := ctx.Err(); err != nil {
		return Revocation{}, fmt.Errorf("identity: revoke: %w", err)
	}
	out := Revocation{Tenant: tenant, WorkloadID: workloadID}
	owner := ownerOf(tenant, workloadID)
	now, err := m.now()
	if err == nil {
		// Enrollments first: see Enroll. Each kind has its own time limit, so a
		// hung enrollment store cannot keep the leases alive.
		var errEnrollments, errLeases error
		out.EnrollmentIDs, errEnrollments = m.revokeAll(ctx, m.enrollments, owner, purposeEnrollment, now)
		out.LeaseIDs, errLeases = m.revokeAll(ctx, m.leases, owner, purposeLease, now)
		err = errors.Join(errEnrollments, errLeases)
	}
	if err != nil {
		out.Err = fmt.Errorf("identity: revoke: %w", err)
	}
	ev := event(actionRevoke, tenant, workloadID)
	ev.Details["leases"] = len(out.LeaseIDs)
	ev.Details["enrollments"] = len(out.EnrollmentIDs)
	m.revoked(ctx, ev, out)
	return out, out.Err
}

// RevokeLease ends one lease of a tenant. Revoking a revoked lease is not an
// error. The workload's other leases and enrollments stay. It looks the lease up
// under ctx; once found, revoking finishes even if ctx ends, within 10 seconds
// if the store honors its context, plus the hook and the audit write.
//
// It returns an error wrapping [ErrNotFound] when the tenant has no such lease.
// When the lookup fails, nothing was revoked, the [WithOnRevoke] hook is not
// called, and the error matches the store's with [errors.Is] but leaves out its
// message, which may quote leaseID (a token passed by mistake). A failure after
// the lookup is a wrapped clock or store error, also given to the hook.
func (m *Manager) RevokeLease(ctx context.Context, tenant, leaseID string) error {
	rec, err := m.leases.Get(ctx, leaseID)
	switch {
	case errors.Is(err, token.ErrNotFound):
		return ErrNotFound
	case err != nil:
		return &lookupError{op: "revoke lease", err: err}
	case !usable(rec, purposeLease) || rec.Scope.Tenant != tenant:
		return ErrNotFound
	}
	out := Revocation{Tenant: tenant, WorkloadID: rec.Scope.WorkloadID, LeaseIDs: []string{rec.ID}}
	if err := m.revoke(ctx, m.leases, rec.ID); err != nil {
		out.Err = fmt.Errorf("identity: revoke lease: %w", err)
	}
	ev := event(actionRevokeLease, tenant, rec.Scope.WorkloadID)
	ev.Details["lease_id"] = rec.ID
	m.revoked(ctx, ev, out)
	return out.Err
}

// List returns the leases of a tenant that are neither revoked nor expired,
// oldest first, of one workload or of all when workloadID is "". A tenant of ""
// selects only leases without a tenant, never those of every tenant. It also
// returns leases that [Manager.Authenticate] refuses as created in the future,
// so that they can be revoked.
//
// The result is not paginated. With no workloadID it reads every tenant's lease
// records, expired ones included until they are purged, and then filters them.
//
// It returns an error wrapping [ErrInvalidClaims], or a wrapped clock or store
// error.
func (m *Manager) List(ctx context.Context, tenant, workloadID string) ([]Lease, error) {
	recs, err := m.list(ctx, m.leases, purposeLease, tenant, workloadID)
	if err != nil {
		return nil, fmt.Errorf("identity: list leases: %w", err)
	}
	var out []Lease
	for _, r := range recs {
		out = append(out, leaseOf(r))
	}
	return out, nil
}

// ListEnrollments is [Manager.List] for enrollments that are neither used,
// revoked nor expired. Like List, it includes records created in the future of
// the server's clock, which [Manager.Enroll] refuses.
func (m *Manager) ListEnrollments(ctx context.Context, tenant, workloadID string) ([]Enrollment, error) {
	recs, err := m.list(ctx, m.enrollments, purposeEnrollment, tenant, workloadID)
	if err != nil {
		return nil, fmt.Errorf("identity: list enrollments: %w", err)
	}
	var out []Enrollment
	for _, r := range recs {
		out = append(out, enrollmentOf(r))
	}
	return out, nil
}

// AuditLosses returns how many audit records could not be written for
// operations that went on anyway: best-effort actions and revocations.
func (m *Manager) AuditLosses() uint64 { return m.losses.Load() }

func (m *Manager) list(ctx context.Context, tm *token.Manager[Claims], purpose, tenant, workloadID string) ([]token.Record[Claims], error) {
	f := token.Filter{Purpose: purpose}
	if workloadID != "" {
		if err := checkKey(tenant, workloadID); err != nil {
			return nil, err
		}
		f.OwnerID = ownerOf(tenant, workloadID)
	} else if !validText(tenant, MaxIDLen) {
		return nil, fmt.Errorf("%w: tenant", ErrInvalidClaims)
	}
	now, err := m.now()
	if err != nil {
		return nil, err
	}
	recs, err := tm.List(ctx, f)
	if err != nil {
		return nil, err
	}
	// The filter is checked again here: a store that ignores part of it must
	// not show another tenant's records.
	return slices.DeleteFunc(recs, func(r token.Record[Claims]) bool {
		return !usable(r, purpose) || !r.Active(now) || r.Scope.Tenant != tenant ||
			(workloadID != "" && r.Scope.WorkloadID != workloadID)
	}), nil
}

// revokeAll revokes the owner's unrevoked records of one purpose and returns
// their IDs, going on after a failed write. It has its own time limit; once
// that has passed, the rest are only counted, to keep the error short.
func (m *Manager) revokeAll(caller context.Context, tm *token.Manager[Claims], owner, purpose string, now time.Time) ([]string, error) {
	ctx, cancel := detached(caller)
	defer cancel()
	recs, err := tm.List(ctx, token.Filter{OwnerID: owner, Purpose: purpose})
	if err != nil {
		return nil, err
	}
	// Working records first: if the time runs out, what is left has expired. The
	// expired ones are revoked too, as they would work again on a clock that
	// stepped back.
	slices.SortStableFunc(recs, func(a, b token.Record[Claims]) int {
		switch ax, bx := a.Expired(now), b.Expired(now); {
		case ax == bx:
			return 0
		case bx:
			return -1
		}
		return 1
	})
	var (
		ids  []string
		errs []error
		left int
	)
	clockErr := m.watchClock()
	for _, r := range recs {
		if r.OwnerID != owner || r.Purpose != purpose || r.Revoked() {
			continue // a store that ignores the filter must not widen the call
		}
		ids = append(ids, r.ID)
		if ctx.Err() != nil {
			left++
			continue
		}
		write, done := context.WithTimeout(ctx, writeTimeout)
		err := tm.Revoke(write, r.ID)
		done()
		if err != nil && !errors.Is(err, token.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	if left > 0 {
		errs = append(errs, fmt.Errorf("%d records not revoked: %w", left, ctx.Err()))
	}
	return ids, errors.Join(append(errs, clockErr())...)
}

// revoked calls the hook and records a revocation, best effort.
func (m *Manager) revoked(ctx context.Context, ev audit.Event, r Revocation) {
	if r.Err != nil {
		ev.Outcome = audit.OutcomeFailure
	}
	// The hook goes first: a slow audit sink must not delay closing
	// connections. The record is deferred so that a hook that panics does not
	// lose it. It is never required: a revocation cannot be refused.
	defer func() { _ = m.record(ctx, ev) }()
	if m.c.onRevoke != nil {
		hook, cancel := detached(ctx)
		defer cancel()
		m.c.onRevoke(hook, r)
	}
}

// record writes ev. It returns an error wrapping [ErrAudit] only when the
// record is required; otherwise a lost record is counted and logged. The
// events of revocations are never required.
func (m *Manager) record(ctx context.Context, ev audit.Event) error {
	if m.c.recorder == nil {
		return nil
	}
	err := m.c.recorder.Record(context.WithoutCancel(ctx), ev)
	if err == nil {
		return nil
	}
	switch a := Action(ev.Action); a {
	case ActionCreateEnrollment, ActionEnroll, ActionRenew:
		if !m.c.bestEffort[a] {
			return fmt.Errorf("%w: %w", ErrAudit, err)
		}
	}
	m.losses.Add(1)
	m.c.logger.WarnContext(ctx, "identity: audit record lost", "action", ev.Action, "error", err)
	return nil
}

// discard revokes a record whose token is not handed out. If it fails the
// record stays until it expires; nobody holds its token.
func (m *Manager) discard(ctx context.Context, tm *token.Manager[Claims], id string) {
	if err := m.revoke(ctx, tm, id); err != nil {
		m.c.logger.WarnContext(ctx, "identity: cannot revoke an unused record", "id", id, "error", err)
	}
}

// revoke revokes one record, even if ctx has ended.
func (m *Manager) revoke(ctx context.Context, tm *token.Manager[Claims], id string) error {
	if _, err := m.now(); err != nil {
		return err
	}
	work, cancel := detached(ctx)
	defer cancel()
	clockErr := m.watchClock()
	if err := tm.Revoke(work, id); err != nil {
		return err
	}
	return clockErr()
}

// tokenClock is the clock of both token managers. It counts an unusable
// reading and hands on the first millisecond after the Unix epoch instead: a
// store keeps that as a time that was set, so a revocation still holds, and
// auth/token can make an ID from it, which it cannot before the epoch.
func (m *Manager) tokenClock() time.Time {
	t := m.c.now()
	if !usableTime(t) {
		m.badClock.Add(1)
		return time.UnixMilli(1)
	}
	return t
}

// usableTime reports whether t is after the Unix epoch, to the millisecond.
func usableTime(t time.Time) bool { return t.UnixMilli() > 0 }

// watchClock returns a function that reports whether auth/token got an unusable
// reading since watchClock was called: it reads the clock itself, so a check
// before calling it is not enough. A bad reading of a concurrent call is
// reported too: that can only refuse more.
func (m *Manager) watchClock() func() error {
	before := m.badClock.Load()
	return func() error {
		if m.badClock.Load() != before {
			return errClock
		}
		return nil
	}
}

// now reads the clock for a decision or a revocation.
func (m *Manager) now() (time.Time, error) {
	t := m.c.now().Round(0)
	if !usableTime(t) {
		return t, errClock
	}
	return t, nil
}

// ahead reports whether r says it was created later than the clock allows: it
// was written while a clock ran ahead, or this one has stepped back.
func ahead(r token.Record[Claims], now time.Time) bool {
	return r.CreatedAt.After(now.Add(maxClockSkew))
}

// grantDetails adds what an enrollment grants to the details of its audit
// event. Attribute values stay out: they may be private, and the recorder drops
// details that grow too large. The digest is the SHA-256 of the claims as
// encoding/json writes them.
func grantDetails(d map[string]any, c Claims, cidrs []netip.Prefix) {
	if data, err := json.Marshal(c); err == nil { // strings only: no error
		sum := sha256.Sum256(data)
		d["claims_digest"] = "sha256:" + hex.EncodeToString(sum[:])
	}
	if c.Parent != "" {
		d["parent"] = c.Parent
	}
	if len(c.Attributes) > 0 {
		d["attribute_keys"] = slices.Sorted(maps.Keys(c.Attributes))
	}
	if len(cidrs) > 0 {
		s := make([]string, len(cidrs))
		for i, p := range cidrs {
			s[i] = p.String()
		}
		d["cidrs"] = s
	}
}

// lookupError is a failed lookup by an ID the caller passed. It matches the
// store's error with errors.Is but does not repeat its message, which may quote
// that ID: a caller can pass a token by mistake.
type lookupError struct {
	op  string
	err error
}

func (e *lookupError) Error() string {
	return "identity: " + e.op + ": the store could not look up the lease"
}

// Is reports whether the store's error matches target.
func (e *lookupError) Is(target error) bool { return errors.Is(e.err, target) }

// detached returns a context that outlives the caller's, with its own limit.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

func (m *Manager) authenticate(ctx context.Context, tm *token.Manager[Claims], purpose, raw string, ip netip.Addr) (token.Record[Claims], error) {
	now, err := m.now()
	if err != nil {
		return token.Record[Claims]{}, fmt.Errorf("identity: authenticate: %w", err)
	}
	clockErr := m.watchClock()
	rec, err := tm.Authenticate(ctx, raw, ip)
	if err := clockErr(); err != nil {
		return token.Record[Claims]{}, fmt.Errorf("identity: authenticate: %w", err)
	}
	switch {
	case errors.Is(err, token.ErrInvalid):
		return token.Record[Claims]{}, ErrInvalid
	case err != nil:
		return token.Record[Claims]{}, fmt.Errorf("identity: authenticate: %w", err)
	case !usable(rec, purpose) || ahead(rec, now):
		return token.Record[Claims]{}, ErrInvalid
	}
	return rec, nil
}

// usable reports whether a stored record is one this package could have
// written: of the wanted kind, naming a workload and with an expiry.
func usable(r token.Record[Claims], purpose string) bool {
	return r.Purpose == purpose && r.Scope.WorkloadID != "" && !r.ExpiresAt.IsZero()
}

func leaseOf(r token.Record[Claims]) Lease {
	return Lease{ID: r.ID, Claims: r.Scope.clone(), ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt}
}

func enrollmentOf(r token.Record[Claims]) Enrollment {
	return Enrollment{
		ID: r.ID, Claims: r.Scope.clone(), CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt,
		CIDRs: slices.Clone(r.CIDRs),
	}
}

func event[A ~string](action A, tenant, workloadID string) audit.Event {
	details := map[string]any{}
	if tenant != "" {
		details["tenant"] = tenant
	}
	return audit.Event{
		Action:  string(action),
		Target:  audit.Target{Kind: "workload", ID: workloadID},
		Details: details,
	}
}

// workloadEvent is the event of something the workload did with its token.
func workloadEvent(action Action, r token.Record[Claims]) audit.Event {
	ev := event(action, r.Scope.Tenant, r.Scope.WorkloadID)
	ev.Actor = audit.Actor{Kind: "workload", ID: r.Scope.WorkloadID}
	ev.Details["lease_id"] = r.ID
	return ev
}
