package egress

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"

	approval "github.com/aurimasniekis/go-x/approval/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// request decides one HTTP request.
func (d *Decider) request(ctx context.Context, rules current, op gateway.Operation, first bool) (gateway.Verdict, error) {
	in := d.input(ActionRequest, op.Identity, op.Host, op.Port)
	in.Request = &Request{
		Method: op.Method, Scheme: op.Scheme, Path: op.Path, Query: op.Query,
		Name: op.Name, Resource: op.Resource,
	}
	r, err := d.judge(ctx, rules, in, false)
	if err != nil {
		return gateway.Verdict{}, err
	}
	switch {
	case r.effect == policy.EffectDeny:
		return denied(r), nil
	case r.demand == demandPassthrough:
		return refuse(CodeTLSMode, "this host must not be inspected"), nil
	case r.effect == policy.EffectRequireApproval && len(r.approvals) == 0:
		// Nobody is named to approve it.
		return refuse(CodeDenied, "denied by policy"), nil
	}
	verdict := gateway.Verdict{Allow: true, Credential: r.credential, AuditRequired: r.audit || r.credential != ""}
	if r.maxBody != nil {
		verdict.MaxBody = *r.maxBody
		if verdict.MaxBody == 0 {
			verdict.MaxBody = -1 // the gateway reads 0 as its default
		}
	}
	if len(r.approvals) == 0 {
		return verdict, nil
	}
	if d.approvals == nil {
		return refuse(CodeApprovalUnavailable, "an approval is required and none can be given here"), nil
	}
	verdict.AuditRequired = true
	verdict.Revalidate = revalidateApproved
	if !first {
		return d.stillApproved(ctx, op, verdict)
	}
	return d.approve(ctx, rules, op, r, verdict)
}

// approve files the request for an approval, or spends the approved one.
func (d *Decider) approve(ctx context.Context, rules current, op gateway.Operation, r ruling, verdict gateway.Verdict) (gateway.Verdict, error) {
	if op.BodyDigest == nil {
		return gateway.Verdict{}, fmt.Errorf("%w: no body digest for an approval", ErrUnsupported)
	}
	limit := d.maxBody
	if r.maxBody != nil {
		limit = min(limit, *r.maxBody)
	}
	body, err := op.BodyDigest(ctx, limit)
	switch {
	case errors.Is(err, gateway.ErrBodyTooLarge):
		return refuse(CodeBodyTooLarge, "the request body is too large to approve"), nil
	case err != nil:
		return gateway.Verdict{}, fmt.Errorf("egress: body digest: %w", err)
	}
	operation := d.operation(op, r, body)
	req := requirement(r.approvals)
	req.Revision = rules.main.revision + "+" + rules.emergency.revision
	req.PolicyDigest = digestOf(slices.Compact(slices.Sorted(slices.Values(r.digests))))
	req.Permission = digestOf([]any{r.credential, r.maxBody, r.audit})

	filed, err := d.approvals.Request(ctx, operation, req)
	switch {
	case errors.Is(err, approval.ErrTooManyPending):
		return refuse(CodeApprovalLimit, "too many requests are waiting for approval"), nil
	case err != nil:
		return gateway.Verdict{}, fmt.Errorf("%w: request: %w", ErrApprovals, err)
	}
	pending := refuse(CodeApprovalRequired, "this operation needs an approval")
	pending.Details = map[string]string{DetailApprovalID: filed.ID}
	if filed.State != approval.Approved {
		return pending, nil
	}

	// The place is taken before the approval is spent, so that a spent one is
	// never forgotten for lack of room.
	key := flowKey(op)
	if !d.flows.reserve(key, d.clock.Now()) {
		return refuse(CodeApprovalUnavailable, "too many approved operations are running"), nil
	}
	spent := false
	defer func() {
		if !spent {
			d.flows.release(key)
		}
	}()
	_, err = d.approvals.Consume(ctx, filed.ID, operation, req)
	switch {
	case errors.Is(err, approval.ErrNotApproved), errors.Is(err, approval.ErrUsed), errors.Is(err, approval.ErrExpired),
		errors.Is(err, approval.ErrInvalidated), errors.Is(err, approval.ErrMismatch):
		return pending, nil
	case err != nil:
		return gateway.Verdict{}, fmt.Errorf("%w: consume: %w", ErrApprovals, err)
	}
	spent = true
	d.flows.commit(key, filed.ID, requestDigest(op), d.clock.Now())
	return verdict, nil
}

// stillApproved answers a re-decision of a request that needs an approval: it
// goes on only if this flow spent one that has not been withdrawn since.
func (d *Decider) stillApproved(ctx context.Context, op gateway.Operation, verdict gateway.Verdict) (gateway.Verdict, error) {
	unapproved := refuse(CodeApprovalRequired, "this operation needs an approval")
	id, ok := d.flows.get(flowKey(op), requestDigest(op), d.clock.Now())
	if !ok {
		return unapproved, nil
	}
	request, err := d.approvals.Get(ctx, id)
	if err != nil {
		return gateway.Verdict{}, fmt.Errorf("%w: get: %w", ErrApprovals, err)
	}
	switch request.State {
	case approval.Approved, approval.Used, approval.Expired:
		return verdict, nil
	default:
		return unapproved, nil
	}
}

// operation is what an approver agrees to: everything the Decider knows that
// changes the effect. Request headers are not part of it.
func (d *Decider) operation(op gateway.Operation, r ruling, body [32]byte) approval.Operation {
	address := net.JoinHostPort(op.Host, strconv.Itoa(int(op.Port)))
	parameters := map[string]any{
		"method": op.Method, "scheme": op.Scheme, "host": op.Host, "port": int(op.Port),
		"path": op.Path, "query": op.Query, "body_sha256": hex.EncodeToString(body[:]),
	}
	if r.credential != "" {
		parameters["credential"] = r.credential
	}
	if op.Name != "" {
		parameters["name"] = op.Name
		parameters["resource"] = op.Resource
	}
	out := approval.Operation{
		Tenant: op.Identity.Tenant, Requester: op.Identity.ID,
		Action: ActionRequest, Resource: op.Scheme + "://" + address + op.Path,
		Parameters: parameters,
	}
	if d.parties != nil {
		p := d.parties(op.Identity)
		out.Executor, out.Originator, out.Owner = p.Executor, p.Originator, p.Owner
	}
	return out
}

// digestOf hashes plain data; json.Marshal sorts the keys of maps and cannot
// fail for what is given here.
func digestOf(v any) string {
	data, _ := json.Marshal(v)
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// requestDigest tells the requests of a flow apart, without the body.
func requestDigest(op gateway.Operation) string {
	return digestOf([]any{op.Host, op.Port, op.Scheme, op.Method, op.Path, op.Query})
}
