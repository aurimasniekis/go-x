package approval

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

// Audit actions.
const (
	actionRequest = "approval.request"
	actionDecide  = "approval.decide"
	actionCancel  = "approval.cancel"
	actionRevoke  = "approval.revoke"
	actionConsume = "approval.consume"
	// actionRequire is a change of the requirement of an open request, and
	// actionInvalidate its end by a policy change.
	actionRequire    = "approval.require"
	actionInvalidate = "approval.invalidate"

	refusedTimeout = 5 * time.Second
	// reasonAdministrator marks a revocation by an administrator.
	reasonAdministrator = "administrator"
)

// event describes an action on r. Parameters and comments are left out: they
// may hold private data, and the digest identifies the operation.
func (m *Manager) event(action, actor string, r Request) audit.Event {
	details := map[string]any{
		"digest":    r.Digest,
		"action":    r.Operation.Action,
		"resource":  r.Operation.Resource,
		"requester": r.Operation.Requester,
		"state":     string(r.State),
		"uses_left": r.UsesLeft,
	}
	for name, v := range map[string]string{
		"tenant": r.Operation.Tenant, "executor": r.Operation.Executor, "originator": r.Operation.Originator,
		"owner": r.Operation.Owner, "revision": r.Requirement.Revision,
	} {
		if v != "" {
			details[name] = v
		}
	}
	return audit.Event{
		Action:  action,
		Actor:   audit.Actor{ID: actor},
		Target:  audit.Target{Kind: "approval", ID: r.ID},
		Outcome: audit.OutcomeSuccess,
		Details: details,
	}
}

// record writes e, in the transaction q when the sink can do that.
func (m *Manager) record(ctx context.Context, q Querier, e audit.Event) error {
	if m.recorder == nil {
		return nil
	}
	err := audit.ErrTxUnsupported
	if q != nil {
		err = m.recorder.RecordTx(ctx, q, e)
	}
	if errors.Is(err, audit.ErrTxUnsupported) {
		err = m.recorder.Record(ctx, e)
	}
	if err != nil {
		if m.auditError != nil {
			m.auditError(ctx, e, err)
		}
		return fmt.Errorf("record audit event: %w", err)
	}
	return nil
}

// require records e. The loss is an error unless req allows best effort.
func (m *Manager) require(ctx context.Context, q Querier, e audit.Event, req Requirement) error {
	if err := m.record(ctx, q, e); err != nil && !req.AuditBestEffort {
		return err
	}
	return nil
}

// changeHook records e with the change. A restrictive change is kept when that
// fails.
func (m *Manager) changeHook(e audit.Event, req Requirement, restrictive bool) Hook {
	req.AuditBestEffort = req.AuditBestEffort || restrictive
	return func(ctx context.Context, q Querier, _ Request) error { return m.require(ctx, q, e, req) }
}

// refused records an attempt that was turned down. It does nothing for other
// errors. Inside a caller's transaction a sink that can write in it does, so
// that it does not wait for that transaction; the event then goes with it.
func (m *Manager) refused(ctx context.Context, o ops, action, actor string, r Request, why error) {
	if !isRefusal(why) {
		return
	}
	e := m.event(action, actor, r)
	e.Outcome, e.Reason = audit.OutcomeDenied, why.Error()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusedTimeout)
	defer cancel()
	// The refusal stands whether or not it is recorded; record reports a loss.
	_ = m.record(ctx, o.q, e)
}

func isRefusal(err error) bool {
	return slices.ContainsFunc([]error{
		ErrNotPending, ErrNotApproved, ErrExpired, ErrUsed, ErrMismatch,
		ErrInvalidated, ErrInvalidRequirement, ErrNotFound, ErrCorrupt, ErrStaleVote, ErrSelfApproval, ErrExcluded, ErrNotApprover, ErrDuplicateVote, ErrWrongStep, ErrNotRequester,
	}, func(target error) bool { return errors.Is(err, target) })
}
