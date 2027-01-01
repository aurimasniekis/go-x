package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// cleanupTimeout bounds the work that must finish although the caller left:
// revocation, undoing a refused issue and the revocation hook.
const cleanupTimeout = 10 * time.Second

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
}

// New returns a Manager that keeps enrollments in the first store and leases in
// the second. They may be the same store, and that store may hold other tokens
// of the same scope type.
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
		token.WithClock(m.c.now),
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
	ev := event(ActionCreateEnrollment, claims.Tenant, claims.WorkloadID)
	ev.Details["enrollment_id"] = rec.ID
	ev.Details["expires_at"] = rec.ExpiresAt.UTC()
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
	rec, err := authenticate(ctx, m.enrollments, purposeEnrollment, enrollment, ip)
	if err != nil {
		return "", Lease{}, err
	}
	claims := rec.Scope
	// The lease is stored first and the enrollment used second. Revoke ends
	// enrollments before leases, so either this call finds its enrollment
	// already revoked, or Revoke finds the lease. The lease is not a child of
	// the enrollment: using the enrollment revokes it.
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
	won, err := m.enrollments.RevokeReport(ctx, rec.ID)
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
// It returns [ErrInvalid], or a wrapped store error, which a server should
// answer as its own failure and not as a bad credential.
func (m *Manager) Authenticate(ctx context.Context, lease string, ip netip.Addr) (Lease, error) {
	rec, err := authenticate(ctx, m.leases, purposeLease, lease, ip)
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
// It returns [ErrInvalid] or a wrapped store error.
func (m *Manager) Validate(ctx context.Context, leaseID string) (Lease, error) {
	rec, err := m.leases.ValidateID(ctx, leaseID)
	if err := refused(err, "validate"); err != nil {
		return Lease{}, err
	}
	if !usable(rec, purposeLease) {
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
	rec, err := authenticate(ctx, m.leases, purposeLease, lease, ip)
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
		now := m.c.now().Round(0)
		if !r.Active(now) {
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
// Once started it finishes even if ctx ends, within a few seconds. After an
// error some tokens may still work: call it again.
//
// It returns an error wrapping [ErrInvalidClaims], or a wrapped context or
// store error. The [Revocation] is also given to the [WithOnRevoke] hook.
func (m *Manager) Revoke(ctx context.Context, tenant, workloadID string) (Revocation, error) {
	if err := checkKey(tenant, workloadID); err != nil {
		return Revocation{}, err
	}
	if err := ctx.Err(); err != nil {
		return Revocation{}, fmt.Errorf("identity: revoke: %w", err)
	}
	work, cancel := detached(ctx)
	defer cancel()
	out := Revocation{Tenant: tenant, WorkloadID: workloadID}
	owner := ownerOf(tenant, workloadID)
	// Enrollments first: see Enroll.
	var errEnrollments, errLeases error
	out.EnrollmentIDs, errEnrollments = revokeAll(work, m.enrollments, owner, purposeEnrollment)
	out.LeaseIDs, errLeases = revokeAll(work, m.leases, owner, purposeLease)
	err := errors.Join(errEnrollments, errLeases)
	ev := event(actionRevoke, tenant, workloadID)
	ev.Details["leases"] = len(out.LeaseIDs)
	ev.Details["enrollments"] = len(out.EnrollmentIDs)
	m.revoked(ctx, ev, err, out)
	if err != nil {
		return out, fmt.Errorf("identity: revoke: %w", err)
	}
	return out, nil
}

// RevokeLease ends one lease of a tenant. Revoking a revoked lease is not an
// error. The workload's other leases and enrollments stay. Once started it
// finishes even if ctx ends, within a few seconds.
//
// It returns an error wrapping [ErrNotFound] when the tenant has no such lease,
// or a wrapped store error.
func (m *Manager) RevokeLease(ctx context.Context, tenant, leaseID string) error {
	rec, err := m.leases.Get(ctx, leaseID)
	switch {
	case errors.Is(err, token.ErrNotFound):
		return ErrNotFound
	case err != nil:
		return fmt.Errorf("identity: revoke lease: %w", err)
	case !usable(rec, purposeLease) || rec.Scope.Tenant != tenant:
		return ErrNotFound
	}
	work, cancel := detached(ctx)
	defer cancel()
	err = m.leases.Revoke(work, rec.ID)
	ev := event(actionRevokeLease, tenant, rec.Scope.WorkloadID)
	ev.Details["lease_id"] = rec.ID
	m.revoked(ctx, ev, err, Revocation{Tenant: tenant, WorkloadID: rec.Scope.WorkloadID, LeaseIDs: []string{rec.ID}})
	if err != nil {
		return fmt.Errorf("identity: revoke lease: %w", err)
	}
	return nil
}

// List returns the working leases of a tenant, oldest first, of one workload or
// of all when workloadID is "". A tenant of "" selects only leases without a
// tenant, never those of every tenant. The result is not paginated.
//
// It returns an error wrapping [ErrInvalidClaims], or a wrapped store error.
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

// ListEnrollments is [Manager.List] for enrollments that can still be used.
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
	recs, err := tm.List(ctx, f)
	if err != nil {
		return nil, err
	}
	now := m.c.now()
	// The filter is checked again here: a store that ignores part of it must
	// not show another tenant's records.
	return slices.DeleteFunc(recs, func(r token.Record[Claims]) bool {
		return !usable(r, purpose) || !r.Active(now) || r.Scope.Tenant != tenant ||
			(workloadID != "" && r.Scope.WorkloadID != workloadID)
	}), nil
}

// revokeAll revokes the owner's unrevoked records of one purpose and returns
// the IDs it tried, going on after a failure.
func revokeAll(ctx context.Context, tm *token.Manager[Claims], owner, purpose string) ([]string, error) {
	recs, err := tm.List(ctx, token.Filter{OwnerID: owner, Purpose: purpose})
	if err != nil {
		return nil, err
	}
	var (
		ids  []string
		errs []error
	)
	for _, r := range recs {
		if r.OwnerID != owner || r.Purpose != purpose || r.Revoked() {
			continue // a store that ignores the filter must not widen the call
		}
		ids = append(ids, r.ID)
		if err := tm.Revoke(ctx, r.ID); err != nil && !errors.Is(err, token.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return ids, errors.Join(errs...)
}

// revoked records a revocation, best effort, and calls the hook.
func (m *Manager) revoked(ctx context.Context, ev audit.Event, failure error, r Revocation) {
	// The hook goes first: a slow audit sink must not delay closing
	// connections.
	if m.c.onRevoke != nil {
		hook, cancel := detached(ctx)
		defer cancel()
		m.c.onRevoke(hook, r)
	}
	if failure != nil {
		ev.Outcome = audit.OutcomeFailure
	}
	_ = m.record(ctx, ev) // never required: a revocation cannot be refused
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
	work, cancel := detached(ctx)
	defer cancel()
	if err := tm.Revoke(work, id); err != nil {
		m.c.logger.WarnContext(ctx, "identity: cannot revoke an unused record", "id", id, "error", err)
	}
}

// detached returns a context that outlives the caller's, with its own limit.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

func authenticate(ctx context.Context, tm *token.Manager[Claims], purpose, raw string, ip netip.Addr) (token.Record[Claims], error) {
	rec, err := tm.Authenticate(ctx, raw, ip)
	if err := refused(err, "authenticate"); err != nil {
		return token.Record[Claims]{}, err
	}
	if !usable(rec, purpose) {
		return token.Record[Claims]{}, ErrInvalid
	}
	return rec, nil
}

func refused(err error, what string) error {
	switch {
	case errors.Is(err, token.ErrInvalid):
		return ErrInvalid
	case err != nil:
		return fmt.Errorf("identity: %s: %w", what, err)
	}
	return nil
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
