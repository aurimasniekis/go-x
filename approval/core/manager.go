package approval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/ulid"
)

const (
	idPrefix     = "apr"
	defaultLimit = 100
	maxLimit     = 1000
	// maxAttempts bounds the retries after ErrConflict. A conflict means
	// another write got through, and a request takes at most MaxSteps*MaxCount
	// votes and MaxUses uses, so a working store never gets close.
	maxAttempts = 10000
)

// Manager runs approval requests over a [Store]. Create it with [New]. It is
// safe for concurrent use.
//
// The Manager does not decide who may see or file a request. The application
// checks the caller's tenant and rights before it calls Request, Get, List or
// Wait, and passes authenticated identities as actors.
type Manager struct {
	store    Store
	resolver Resolver

	clock      clock.Clock
	recorder   *audit.Recorder
	auditError func(context.Context, audit.Event, error)
	bus        *pubsub.Bus[Change]
	newID      func() (string, error)
	maxPending int
	poll       time.Duration

	administrator Administrator
}

// New returns a Manager over store that asks resolver who may decide. It
// returns an error wrapping [ErrInvalidOption] for a nil store or resolver or
// an unusable option value.
func New(store Store, resolver Resolver, opts ...Option) (*Manager, error) {
	if store == nil || resolver == nil {
		return nil, fmt.Errorf("%w: a store and a resolver are required", ErrInvalidOption)
	}
	m := &Manager{
		store: store, resolver: resolver, clock: clock.System(),
		maxPending: DefaultMaxPending, poll: DefaultPollInterval,
	}
	for _, o := range opts {
		o(m)
	}
	if m.maxPending < 1 || m.poll <= 0 {
		return nil, fmt.Errorf("%w: the pending limit and poll interval must be positive", ErrInvalidOption)
	}
	if m.bus == nil {
		m.bus = pubsub.New[Change]()
	}
	if m.newID == nil {
		g := ulid.NewGenerator(ulid.WithClock(m.clock.Now))
		m.newID = func() (string, error) { return g.NewPrefixed(idPrefix) }
	}
	return m, nil
}

// now is the clock's time at the precision stores keep.
func (m *Manager) now() time.Time { return m.clock.Now().UTC().Truncate(time.Millisecond) }

// ops is the store, either on its own or bound to a caller's transaction.
type ops struct {
	insert  func(context.Context, Request, int, Hook) (Request, bool, error)
	get     func(context.Context, string) (Request, error)
	save    func(context.Context, Request, *Decision, Hook) error
	consume func(context.Context, Consumption, Hook) (Request, bool, error)
	publish func(Change)
	// q is the caller's transaction, nil when there is none.
	q Querier
}

func (m *Manager) ops() ops {
	return ops{
		insert: m.store.Insert, get: m.store.Get, save: m.store.Save, consume: m.store.Consume,
		publish: func(c Change) { m.bus.Publish(c.ID, c) },
	}
}

func (m *Manager) txOps(q Querier) (ops, error) {
	ts, ok := m.store.(TxStore)
	if !ok {
		return ops{}, ErrTxUnsupported
	}
	return ops{
		q: q,
		insert: func(ctx context.Context, r Request, n int, h Hook) (Request, bool, error) {
			return ts.InsertTx(ctx, q, r, n, h)
		},
		get: func(ctx context.Context, id string) (Request, error) { return ts.GetTx(ctx, q, id) },
		save: func(ctx context.Context, r Request, d *Decision, h Hook) error {
			return ts.SaveTx(ctx, q, r, d, h)
		},
		consume: func(ctx context.Context, c Consumption, h Hook) (Request, bool, error) {
			return ts.ConsumeTx(ctx, q, c, h)
		},
		publish: func(c Change) {
			if after, ok := q.(interface{ AfterCommit(func()) }); ok {
				after.AfterCommit(func() { m.bus.Publish(c.ID, c) })
			}
		},
	}, nil
}

func (o ops) changed(r Request) {
	o.publish(Change{ID: r.ID, Tenant: r.Operation.Tenant, State: r.State})
}

// Request files a request to approve op. There is one open request (pending,
// or approved with uses left, and not expired) per operation and scope, so a
// retrying caller does not pile up requests: when one exists it is returned.
// Read the State: an approved one can be consumed right away.
//
// When the open request was collected under a requirement that does not cover
// req in every respect, req replaces it as a whole, weaker parts included. The
// votes that still count are kept, which may approve the request or make it
// pending again. Once somebody has approved, Uses and ValidFor never grow, no
// invalidation strategy is dropped, and PolicyDigest, Revision and Permission
// stay. An approval reached this way is valid from the latest vote that counts;
// when that is over already, Request files a new request. When an [Invalidation] strategy says the change ends it,
// it becomes [Invalidated] and a new request is filed.
//
// It returns errors wrapping [ErrInvalidOperation], [ErrInvalidRequirement],
// [ErrTooManyPending], and errors of the store and of the audit recorder.
func (m *Manager) Request(ctx context.Context, op Operation, req Requirement) (Request, error) {
	return m.request(ctx, m.ops(), op, req)
}

// RequestTx is [Manager.Request] in the caller's transaction. It returns
// [ErrTxUnsupported] when the store is not a [TxStore]. Roll back on any error.
func (m *Manager) RequestTx(ctx context.Context, q Querier, op Operation, req Requirement) (Request, error) {
	o, err := m.txOps(q)
	if err != nil {
		return Request{}, err
	}
	return m.request(ctx, o, op, req)
}

func (m *Manager) request(ctx context.Context, o ops, op Operation, req Requirement) (Request, error) {
	norm, canonical, err := op.normalize()
	if err != nil {
		return Request{}, err
	}
	req, err = req.normalize()
	if err != nil {
		return Request{}, err
	}
	for range maxAttempts {
		var id string
		id, err = m.newID()
		if err != nil || id == "" {
			return Request{}, fmt.Errorf("approval: make a request ID: %w", errors.Join(ErrInvalidOption, err))
		}
		now := m.now()
		r := Request{
			ID: id, Operation: norm, Digest: digestOf(canonical), Requirement: req,
			State: Pending, Step: 1, UsesLeft: req.Uses,
			CreatedAt: now, ExpiresAt: now.Add(req.DecideIn), Version: 1,
		}
		stored, inserted, insertErr := o.insert(ctx, r, m.maxPending, func(ctx context.Context, q Querier, r Request) error {
			return m.require(ctx, q, m.event(actionRequest, r.Operation.Requester, r), r.Requirement)
		})
		if insertErr != nil {
			return Request{}, fmt.Errorf("approval: request: %w", insertErr)
		}
		if inserted {
			o.changed(stored)
			return stored, nil
		}
		joined, ended, joinErr := m.join(ctx, o, stored, req)
		switch {
		case errors.Is(joinErr, ErrConflict):
			err = joinErr
		case joinErr != nil:
			return Request{}, fmt.Errorf("approval: request %s: %w", stored.ID, joinErr)
		case !ended:
			return joined, nil
		}
		// It ended or changed under us: look again.
	}
	return Request{}, fmt.Errorf("approval: request: %w", errors.Join(ErrConflict, err))
}

// join brings the open request r in line with the current requirement. ended
// reports that r is no longer open.
func (m *Manager) join(ctx context.Context, o ops, r Request, current Requirement) (_ Request, ended bool, err error) {
	now := m.now()
	if r = r.At(now); r.State != Pending && r.State != Approved {
		return r, true, nil
	}
	ends, err := invalidates(r.Requirement, current)
	if err != nil {
		return r, false, err
	}
	if ends {
		_, err := m.invalidate(ctx, o, r, r.Operation.Requester)
		return r, true, err
	}
	if covers(r.Requirement, current) {
		return r, false, nil
	}
	next, err := m.adopt(ctx, o, r, current, r.Operation.Requester)
	// A shorter validity or fewer uses may leave nothing to join.
	return next, next.State != Pending && next.State != Approved, err
}

// invalidate stores the end of r by a policy change.
func (m *Manager) invalidate(ctx context.Context, o ops, r Request, actor string) (Request, error) {
	r.State, r.Step, r.ClosedAt = Invalidated, 0, m.now()
	if err := o.save(ctx, r, nil, m.changeHook(m.event(actionInvalidate, actor, r), r.Requirement, true)); err != nil {
		return r, err
	}
	r.Version++
	o.changed(r)
	return r, nil
}

// adopt replaces the requirement of the open request r with req. The votes
// that still count are kept and uses already spent stay spent. Votes given
// under stricter conditions are not carried into looser ones: once there is an
// approving vote, the uses and validity cannot grow, no invalidation strategy
// is dropped, and PolicyDigest, Revision and Permission stay. A takeover that
// approves does not start the validity anew.
func (m *Manager) adopt(ctx context.Context, o ops, r Request, req Requirement, actor string) (Request, error) {
	now := m.now()
	stored, asked := r.Requirement, req
	spent := stored.Uses - r.UsesLeft
	wasApproved := r.State == Approved
	if slices.ContainsFunc(r.Decisions, func(d Decision) bool { return d.Approve }) {
		req.Uses, req.ValidFor = min(req.Uses, stored.Uses), min(req.ValidFor, stored.ValidFor)
		req = req.withStrategies(append(req.strategies(), stored.strategies()...))
		// The strategies compare with what the votes were given under.
		req.PolicyDigest, req.Revision, req.Permission = stored.PolicyDigest, stored.Revision, stored.Permission
	}
	r.Requirement, r.UsesLeft = req, max(req.Uses-spent, 0)
	step, _, voted := progress(r.Operation, req, r.Decisions)
	switch {
	case r.UsesLeft == 0:
		r.State, r.Step, r.ClosedAt = Used, 0, now
	case step > 0 && wasApproved:
		r.State, r.Step, r.ApprovedAt, r.ExpiresAt = Pending, step, time.Time{}, now.Add(req.DecideIn)
	case step > 0:
		r.Step, r.ExpiresAt = step, earlier(r.ExpiresAt, now.Add(req.DecideIn))
	case wasApproved:
		r.ExpiresAt = earlier(r.ExpiresAt, r.ApprovedAt.Add(req.ValidFor))
	default:
		// No new vote: the validity runs from the latest one that counts, and
		// may be over already.
		r.State, r.Step, r.ApprovedAt, r.ExpiresAt = Approved, 0, voted, voted.Add(req.ValidFor)
	}
	// A change that newly approves, or that asks for less in any respect,
	// grants something and needs its record. One that only takes away is kept
	// without it.
	state := r.At(now).State
	grants := state != Used && state != Expired && (!wasApproved && state == Approved || !covers(asked, stored))
	if err := o.save(ctx, r, nil, m.changeHook(m.event(actionRequire, actor, r), req, !grants)); err != nil {
		return r, err
	}
	r.Version++
	o.changed(r)
	return r.At(now), nil
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// Decide records one vote on a pending request. A rejection ends the request.
// When the open step has its Count of approvals the next step opens, and after
// the last one the request is approved and its validity starts. The
// requirement says who is excluded from approving. While the request is
// pending, anyone in the open step's group may reject it, and so may somebody
// who approved it before and is still in that group.
//
// It returns errors wrapping [ErrInvalidVote], [ErrNotFound], [ErrExpired],
// [ErrNotPending], [ErrWrongStep], [ErrSelfApproval], [ErrExcluded],
// [ErrDuplicateVote], [ErrStaleVote], [ErrInvalidated], [ErrNotApprover], and errors of the resolver, the store and, for an
// approval, the audit recorder.
func (m *Manager) Decide(ctx context.Context, id string, v Vote) (Request, error) {
	return m.decide(ctx, m.ops(), id, v)
}

// DecideTx is [Manager.Decide] in the caller's transaction. It returns
// [ErrTxUnsupported] when the store is not a [TxStore]. Roll back on any
// error. The resolver runs while the transaction is open, so it must not wait
// for a write to the same database.
func (m *Manager) DecideTx(ctx context.Context, q Querier, id string, v Vote) (Request, error) {
	o, err := m.txOps(q)
	if err != nil {
		return Request{}, err
	}
	return m.decide(ctx, o, id, v)
}

func (m *Manager) decide(ctx context.Context, o ops, id string, v Vote) (Request, error) {
	if v.Actor == "" || !validName(v.Actor) || len(v.Comment) > maxCommentBytes || v.Step < 0 || v.Version < 0 {
		return Request{}, fmt.Errorf("%w: an actor is required and text is limited", ErrInvalidVote)
	}
	step := v.Step
	return m.retry(ctx, o, actionDecide, v.Actor, id, func(r Request) (Request, error) {
		if err := pendingError(r.At(m.now())); err != nil {
			return r, err
		}
		if step == 0 {
			step = r.Step // a conflict must not move the vote to a later step
		}
		if r.Step != step || r.Step > len(r.Requirement.Steps) {
			return r, ErrWrongStep
		}
		if why := excluded(v.Actor, r.Operation, r.Requirement); v.Approve && why != nil {
			return r, why
		}
		if v.Version != 0 && v.Version != r.Version {
			return r, ErrStaleVote
		}
		current := r.Requirement.Steps[r.Step-1]
		if v.Approve && hasVoted(r, v.Actor) {
			return r, ErrDuplicateVote
		}
		if err := m.mayVote(ctx, r, v); err != nil {
			return r, err
		}
		now := m.now() // the resolver may have taken a while
		if err := pendingError(r.At(now)); err != nil {
			return r, err
		}
		d := Decision{Step: r.Step, Approvers: current.Approvers, Actor: v.Actor, Approve: v.Approve, Comment: v.Comment, At: now}
		next := r
		next.Decisions = append(slices.Clone(r.Decisions), d)
		if !v.Approve {
			next.State, next.Step, next.ClosedAt = Rejected, 0, now
		} else if open, _, _ := progress(r.Operation, r.Requirement, next.Decisions); open > 0 {
			next.Step = open
		} else {
			next.State, next.Step, next.ApprovedAt = Approved, 0, now
			next.ExpiresAt = now.Add(r.Requirement.ValidFor)
		}
		event := m.event(actionDecide, v.Actor, next)
		event.Details["step"] = d.Step
		event.Details["approve"] = d.Approve
		err := o.save(ctx, next, &d, m.changeHook(event, r.Requirement, !v.Approve))
		next.Version++
		return next, err
	})
}

// hasVoted reports whether an approval by actor would not count: they already
// count for the open step, have voted in it, or may vote only once.
func hasVoted(r Request, actor string) bool {
	group := r.Requirement.Steps[r.Step-1].Approvers
	_, counted, _ := progress(r.Operation, r.Requirement, r.Decisions)
	return slices.Contains(counted, actor) || slices.ContainsFunc(r.Decisions, func(d Decision) bool {
		return d.Actor == actor && (r.Requirement.DistinctApprovers || d.Step == r.Step && d.Approvers == group)
	})
}

// mayVote asks the resolver whether the actor may cast v: a member of the open
// step's group may, and somebody who approved may reject as long as they are
// still in the group they approved for.
func (m *Manager) mayVote(ctx context.Context, r Request, v Vote) error {
	err := m.resolve(ctx, v.Actor, r.Operation, r.Requirement.Steps[r.Step-1])
	if v.Approve {
		return err
	}
	for _, d := range r.Decisions {
		if !errors.Is(err, ErrNotApprover) {
			break
		}
		if d.Actor == v.Actor {
			err = m.resolve(ctx, v.Actor, r.Operation, Step{Approvers: d.Approvers})
		}
	}
	return err
}

// Cancel withdraws a pending request. Only its requester may. It returns errors
// wrapping [ErrInvalidVote], [ErrNotFound], [ErrNotRequester], [ErrExpired],
// [ErrNotPending], [ErrInvalidated] and errors of the store.
func (m *Manager) Cancel(ctx context.Context, id, actor string) (Request, error) {
	return m.cancel(ctx, m.ops(), id, actor)
}

// CancelTx is [Manager.Cancel] in the caller's transaction. It returns
// [ErrTxUnsupported] when the store is not a [TxStore].
func (m *Manager) CancelTx(ctx context.Context, q Querier, id, actor string) (Request, error) {
	o, err := m.txOps(q)
	if err != nil {
		return Request{}, err
	}
	return m.cancel(ctx, o, id, actor)
}

func (m *Manager) cancel(ctx context.Context, o ops, id, actor string) (Request, error) {
	if actor == "" || !validName(actor) {
		return Request{}, fmt.Errorf("%w: an actor is required", ErrInvalidVote)
	}
	return m.retry(ctx, o, actionCancel, actor, id, func(r Request) (Request, error) {
		if actor != r.Operation.Requester {
			return r, ErrNotRequester
		}
		now := m.now()
		if err := pendingError(r.At(now)); err != nil {
			return r, err
		}
		r.State, r.Step, r.ClosedAt = Canceled, 0, now
		err := o.save(ctx, r, nil, m.changeHook(m.event(actionCancel, actor, r), r.Requirement, true))
		r.Version++
		return r, err
	})
}

// Revoke withdraws an approval that still has uses. The actor must be in the
// approver group of one of the steps. With [WithAdministrator], an
// administrator may also end a request that is pending or approved. Uses
// already spent stay spent. It returns errors wrapping [ErrInvalidVote],
// [ErrNotFound], [ErrExpired], [ErrUsed], [ErrInvalidated], [ErrNotApproved],
// [ErrNotApprover] and errors of the resolver, the administrator function and
// the store.
func (m *Manager) Revoke(ctx context.Context, id, actor string) (Request, error) {
	return m.revoke(ctx, m.ops(), id, actor)
}

// RevokeTx is [Manager.Revoke] in the caller's transaction. It returns
// [ErrTxUnsupported] when the store is not a [TxStore].
func (m *Manager) RevokeTx(ctx context.Context, q Querier, id, actor string) (Request, error) {
	o, err := m.txOps(q)
	if err != nil {
		return Request{}, err
	}
	return m.revoke(ctx, o, id, actor)
}

func (m *Manager) revoke(ctx context.Context, o ops, id, actor string) (Request, error) {
	if actor == "" || !validName(actor) {
		return Request{}, fmt.Errorf("%w: an actor is required", ErrInvalidVote)
	}
	return m.retry(ctx, o, actionRevoke, actor, id, func(r Request) (Request, error) {
		now := m.now()
		state := r.At(now).State
		switch state {
		case Pending, Approved:
		case Expired:
			return r, ErrExpired
		case Used:
			return r, ErrUsed
		case Invalidated:
			return r, ErrInvalidated
		case Rejected, Canceled, Revoked:
			return r, ErrNotApproved
		}
		administrator, err := m.mayRevoke(ctx, actor, state, r)
		if err != nil {
			return r, err
		}
		r.State, r.Step, r.ClosedAt = Revoked, 0, now
		event := m.event(actionRevoke, actor, r)
		if administrator {
			event.Reason = reasonAdministrator
		}
		err = o.save(ctx, r, nil, m.changeHook(event, r.Requirement, true))
		r.Version++
		return r, err
	})
}

// mayRevoke says whether actor may end the pending or approved request r, and
// whether only as an administrator. Approvers may end an approval; the
// administrator function is asked when that does not apply.
func (m *Manager) mayRevoke(ctx context.Context, actor string, state State, r Request) (administrator bool, _ error) {
	refused := ErrNotApproved
	if state == Approved {
		for _, step := range r.Requirement.Steps {
			if refused = m.resolve(ctx, actor, r.Operation, step); !errors.Is(refused, ErrNotApprover) {
				break
			}
		}
		if refused == nil {
			return false, nil
		}
	}
	if m.administrator == nil {
		return false, refused
	}
	ok, err := m.administrator(ctx, actor, cloneOperation(r.Operation))
	if err != nil {
		return false, fmt.Errorf("check administrator: %w", err)
	}
	if !ok {
		return false, refused
	}
	return true, nil
}

func pendingError(r Request) error {
	switch r.State {
	case Pending:
		return nil
	case Expired:
		return ErrExpired
	case Invalidated:
		return ErrInvalidated
	case Approved, Rejected, Canceled, Revoked, Used:
	}
	return ErrNotPending
}

func (m *Manager) resolve(ctx context.Context, actor string, op Operation, step Step) error {
	ok, err := m.resolver(ctx, actor, step.Approvers, cloneOperation(op))
	if err != nil {
		return fmt.Errorf("resolve approver: %w", err)
	}
	if !ok {
		return ErrNotApprover
	}
	return nil
}

// cloneOperation keeps a callback from changing the stored parameters.
func cloneOperation(op Operation) Operation {
	op.Parameters, _ = cloneValue(op.Parameters).(map[string]any)
	return op
}

// retry reads the request and applies change until the store takes it.
func (m *Manager) retry(ctx context.Context, o ops, action, actor, id string, change func(Request) (Request, error)) (Request, error) {
	var err error
	for range maxAttempts {
		var r, next Request
		r, err = o.get(ctx, id)
		if err != nil {
			break
		}
		next, err = change(r)
		if err == nil {
			o.changed(next)
			return next, nil
		}
		if !errors.Is(err, ErrConflict) {
			m.refused(ctx, o, action, actor, r, err)
			break
		}
	}
	return Request{}, fmt.Errorf("%s %s: %w", action, id, err)
}

// Consume spends one use of the approved request id, for the operation that is
// about to run. Build op from what will actually be done, never from what the
// client says was approved. current is what the policy asks for now, including
// the scope presented and the policy revision.
//
// The votes must meet current. When they do not, for example because two
// approvers are needed now, nothing is spent: the request takes current over,
// becomes pending again and is returned with an error wrapping
// [ErrNotApproved] and [ErrInsufficient], so the missing decisions can be
// collected. An approval older than current.ValidFor, or one with
// current.Uses already spent, is refused too. When an [Invalidation] strategy
// says the change ends the request, it becomes [Invalidated].
//
// Of any number of concurrent callers at most as many succeed as there are
// uses left. Run the operation only after Consume returned nil, and after the
// transaction committed if [Manager.ConsumeTx] was used. A crash in between
// loses the use.
//
// It returns errors wrapping [ErrInvalidOperation], [ErrInvalidRequirement],
// [ErrNotFound], [ErrMismatch], [ErrExpired], [ErrUsed], [ErrNotApproved],
// [ErrInsufficient], [ErrInvalidated], and errors of the store and the audit
// recorder.
func (m *Manager) Consume(ctx context.Context, id string, op Operation, current Requirement) (Request, error) {
	return m.consume(ctx, m.ops(), id, op, current)
}

// ConsumeTx is [Manager.Consume] in the caller's transaction, so that a use and
// a record of the intent to run the operation commit together. It returns
// [ErrTxUnsupported] when the store is not a [TxStore]. Do not run the
// operation before the commit: rolling back gives the use back. Roll back on
// any error, except that committing after [ErrInsufficient] or
// [ErrInvalidated] keeps that change of the request; rolled back, it is found
// again at the next call.
func (m *Manager) ConsumeTx(ctx context.Context, q Querier, id string, op Operation, current Requirement) (Request, error) {
	o, err := m.txOps(q)
	if err != nil {
		return Request{}, err
	}
	return m.consume(ctx, o, id, op, current)
}

func (m *Manager) consume(ctx context.Context, o ops, id string, op Operation, current Requirement) (Request, error) {
	norm, canonical, err := op.normalize()
	if err != nil {
		return Request{}, err
	}
	current, err = current.normalize()
	if err != nil {
		return Request{}, err
	}
	fail := func(r Request, err error) (Request, error) {
		return r, fmt.Errorf("%s %s: %w", actionConsume, id, err)
	}
	for range maxAttempts {
		r, err := o.get(ctx, id)
		if err != nil {
			m.refused(ctx, o, actionConsume, norm.Requester, Request{ID: id, Operation: norm, Digest: digestOf(canonical)}, err)
			return fail(Request{}, err)
		}
		now := m.now()
		c := Consumption{
			ID: id, Digest: digestOf(canonical), Scope: current.Scope, At: now,
			Limit: current.Uses, ApprovedAfter: now.Add(-current.ValidFor),
		}
		why := refusal(r.At(now), c)
		if errors.Is(why, ErrNotApproved) && outdated(r, current, now) {
			why = ErrExpired
		}
		if why != nil {
			m.refused(ctx, o, actionConsume, norm.Requester, r, why)
			return fail(Request{}, why)
		}
		ends, err := invalidates(r.Requirement, current)
		if err != nil {
			m.refused(ctx, o, actionConsume, norm.Requester, r, err)
			return fail(Request{}, err)
		}
		if ends {
			switch ended, err := m.invalidate(ctx, o, r, norm.Requester); {
			case errors.Is(err, ErrConflict):
				continue
			case err != nil:
				return fail(Request{}, err)
			default:
				m.refused(ctx, o, actionConsume, norm.Requester, ended, ErrInvalidated)
			}
			return fail(Request{}, ErrInvalidated)
		}
		if open, _, _ := progress(r.Operation, current, r.Decisions); open > 0 {
			next, err := m.adopt(ctx, o, r, current, norm.Requester)
			switch {
			case errors.Is(err, ErrConflict):
				continue
			case err != nil:
				return fail(Request{}, err)
			}
			why := fmt.Errorf("%w: %w", ErrNotApproved, ErrInsufficient)
			m.refused(ctx, o, actionConsume, norm.Requester, next, why)
			return fail(next, why)
		}
		used, ok, err := o.consume(ctx, c, func(ctx context.Context, q Querier, r Request) error {
			return m.require(ctx, q, m.event(actionConsume, norm.Requester, r), current)
		})
		if err != nil {
			m.refused(ctx, o, actionConsume, norm.Requester, r, err)
			return fail(Request{}, err)
		}
		if ok {
			o.changed(used)
			return used, nil
		}
		// Something else got there first; the next read says what.
	}
	return fail(Request{}, ErrConflict)
}

// outdated reports whether the pending request r has the votes current asks
// for, but so old that a takeover would find the approval expired already.
func outdated(r Request, current Requirement, now time.Time) bool {
	if r.At(now).State != Pending {
		return false
	}
	open, _, voted := progress(r.Operation, current, r.Decisions)
	return open == 0 && !now.Before(voted.Add(min(current.ValidFor, r.Requirement.ValidFor)))
}

// refusal says why r cannot be used as c asks, or nil.
func refusal(r Request, c Consumption) error {
	if r.Digest != c.Digest || r.Requirement.Scope != c.Scope {
		return ErrMismatch
	}
	switch r.State {
	case Approved:
	case Expired:
		return ErrExpired
	case Used:
		return ErrUsed
	case Invalidated:
		return ErrInvalidated
	case Pending, Rejected, Canceled, Revoked:
		return ErrNotApproved
	}
	if !r.ApprovedAt.After(c.ApprovedAfter) {
		return ErrExpired
	}
	if r.Requirement.Uses-r.UsesLeft >= c.Limit {
		return ErrUsed
	}
	return nil
}

// Get returns the request as it stands now. It returns errors wrapping
// [ErrNotFound] and errors of the store.
func (m *Manager) Get(ctx context.Context, id string) (Request, error) {
	return m.get(ctx, m.ops(), id)
}

// GetTx is [Manager.Get] reading through the caller's transaction. It returns
// [ErrTxUnsupported] when the store is not a [TxStore].
func (m *Manager) GetTx(ctx context.Context, q Querier, id string) (Request, error) {
	o, err := m.txOps(q)
	if err != nil {
		return Request{}, err
	}
	return m.get(ctx, o, id)
}

func (m *Manager) get(ctx context.Context, o ops, id string) (Request, error) {
	r, err := o.get(ctx, id)
	if err != nil {
		return Request{}, fmt.Errorf("approval: get %s: %w", id, err)
	}
	return r.At(m.now()), nil
}

// List returns the requests that match f, oldest first, as they stand now. It
// returns errors wrapping [ErrInvalidOption] for a negative limit or an unknown
// state, and errors of the store.
func (m *Manager) List(ctx context.Context, f Filter) ([]Request, error) {
	switch f.State {
	case "", Pending, Approved, Rejected, Canceled, Revoked, Expired, Used, Invalidated:
	default:
		return nil, fmt.Errorf("%w: unknown state %q", ErrInvalidOption, f.State)
	}
	if f.Limit < 0 {
		return nil, fmt.Errorf("%w: negative limit", ErrInvalidOption)
	}
	if f.Limit == 0 {
		f.Limit = defaultLimit
	}
	f.Limit = min(f.Limit, maxLimit)
	now := m.now()
	list, err := m.store.List(ctx, f, now)
	if err != nil {
		return nil, fmt.Errorf("approval: list: %w", err)
	}
	for i := range list {
		list[i] = list[i].At(now)
	}
	return list, nil
}

// Wait returns the request once it is no longer pending: approved, rejected,
// canceled, expired or already past that. It listens for hints on the bus and
// also reads the store at the poll interval, so a lost hint only delays it.
//
// timeout is required. When it passes with the request still pending, Wait
// returns the request and an error wrapping [ErrWaitTimeout]. It returns errors
// wrapping [ErrInvalidOption] for a timeout that is not positive,
// [ErrNotFound], the context's error and errors of the store.
func (m *Manager) Wait(ctx context.Context, id string, timeout time.Duration) (Request, error) {
	if timeout <= 0 {
		return Request{}, fmt.Errorf("%w: wait needs a positive timeout", ErrInvalidOption)
	}
	sub := m.bus.Subscribe(1, id)
	defer sub.Close()
	deadline := m.clock.After(timeout)
	timedOut := false
	for {
		r, err := m.Get(ctx, id)
		if err != nil || r.State != Pending {
			return r, err
		}
		if timedOut {
			return r, fmt.Errorf("%w: %s", ErrWaitTimeout, id)
		}
		next := min(m.poll, r.ExpiresAt.Sub(m.clock.Now()))
		select {
		case <-ctx.Done():
			return Request{}, fmt.Errorf("approval: wait: %w", ctx.Err())
		case <-deadline:
			timedOut = true
		case <-sub.C():
		case <-m.clock.After(next):
		}
	}
}
