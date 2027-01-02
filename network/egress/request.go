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
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

const reasonApproval = "this operation needs an approval"

// request decides one HTTP request or WebSocket upgrade. It leaves in rules the ones its verdict
// was made with.
func (d *Decider) request(ctx context.Context, rules *current, op gateway.Operation, first bool) (gateway.Verdict, error) {
	r, verdict, err := d.weigh(ctx, *rules, op)
	if err != nil || !verdict.Allow || len(r.approvals) == 0 {
		return verdict, err
	}
	if d.approvals == nil {
		return refuse(CodeApprovalUnavailable, "an approval is required and none can be given here"), nil
	}
	if rules.record != nil {
		// An explanation neither files nor spends.
		return refuse(CodeApprovalRequired, reasonApproval), nil
	}
	if !first {
		return d.stillApproved(ctx, *rules, op, r, verdict)
	}
	if op.BodyDigest == nil {
		return gateway.Verdict{}, fmt.Errorf("%w: no body digest for an approval", ErrUnsupported)
	}
	limit := d.bodyLimit(r)
	body, err := op.BodyDigest(ctx, limit)
	if err != nil {
		return bodyRefused(err)
	}
	// The body can take long to arrive: judge again by the rules of now.
	if *rules, err = d.rules(op.Identity); err != nil {
		return gateway.Verdict{}, err
	}
	r, verdict, err = d.weigh(ctx, *rules, op)
	if err != nil || !verdict.Allow || len(r.approvals) == 0 {
		return verdict, err
	}
	if lower := d.bodyLimit(r); lower < limit {
		if _, err := op.BodyDigest(ctx, lower); err != nil {
			return bodyRefused(err)
		}
	}
	return d.approve(ctx, *rules, op, r, body, verdict)
}

// weigh is what the rules say about a request, before any approval is looked
// at.
func (d *Decider) weigh(ctx context.Context, rules current, op gateway.Operation) (ruling, gateway.Verdict, error) {
	in := d.input(ActionRequest, op.Identity, op.Host, op.Port)
	upgrade := op.Protocol == gateway.ProtocolWebSocket
	in.Request = &Request{
		Method: op.Method, Scheme: op.Scheme, Path: op.Path, Query: op.Query,
		Name: op.Name, Resource: op.Resource, WebSocket: upgrade,
	}
	in.Endpoint = op.Endpoint
	r, err := d.judge(ctx, rules, in, false)
	if err != nil {
		return r, gateway.Verdict{}, err
	}
	switch {
	case r.effect == policy.EffectDeny:
		return r, denied(r), nil
	case r.demand == demandPassthrough:
		return r, refuse(CodeTLSMode, "this host must not be inspected"), nil
	case r.effect == policy.EffectRequireApproval && len(r.approvals) == 0:
		// Nobody is named to approve it.
		return r, refuse(CodeDenied, "denied by policy"), nil
	}
	// Before any approval is looked at, so that none is spent on what cannot
	// run: a transform or an upgrade that is not carried out.
	// gateway/core lets no transform of an endpoint name these.
	if op.Endpoint != "" && r.responseHeaders.touches("location", "content-location", "refresh") {
		return r, refuse(CodeTransform, "an endpoint does not change Location, Content-Location or Refresh"), nil
	}
	switch {
	case !upgrade:
	case !r.webSocket:
		return r, refuse(CodeWebSocket, "no rule allows a WebSocket here"), nil
	case r.maxBody != nil:
		return r, refuse(CodeWebSocket, "a body limit cannot be carried out on a WebSocket"), nil
	case r.maxResponse != nil:
		return r, refuse(CodeWebSocket, "a response limit cannot be carried out on a WebSocket"), nil
	}
	verdict := gateway.Verdict{
		Allow: true, Credential: r.credential, AuditRequired: r.audit || r.credential != "", Upgrade: upgrade,
		RequestHeaders: r.requestHeaders.transform(), ResponseHeaders: r.responseHeaders.transform(),
	}
	if r.maxResponse != nil {
		verdict.MaxResponse = *r.maxResponse
		if verdict.MaxResponse == 0 {
			verdict.MaxResponse = -1 // the gateway reads 0 as no limit
		}
	}
	if r.maxBody != nil {
		verdict.MaxBody = *r.maxBody
		if verdict.MaxBody == 0 {
			verdict.MaxBody = -1 // the gateway reads 0 as its default
		}
	}
	if len(r.approvals) > 0 {
		verdict.AuditRequired = true
		verdict.Revalidate = revalidateApproved
	}
	return r, verdict, nil
}

// bodyLimit is the longest body an approval of r covers.
func (d *Decider) bodyLimit(r ruling) int64 {
	if r.maxBody != nil {
		return min(d.maxBody, *r.maxBody)
	}
	return d.maxBody
}

// bodyRefused answers a body that has no digest.
func bodyRefused(err error) (gateway.Verdict, error) {
	if errors.Is(err, gateway.ErrBodyTooLarge) {
		return refuse(CodeBodyTooLarge, "the request body is too large to approve"), nil
	}
	return gateway.Verdict{}, fmt.Errorf("egress: body digest: %w", err)
}

// asked is the requirement the rules make of a request that needs an approval.
func asked(rules current, r ruling) approval.Requirement {
	req := requirement(r.approvals)
	req.Revision = rules.revision()
	req.PolicyDigest = digestOf(slices.Compact(slices.Sorted(slices.Values(r.digests))))
	permission := []any{r.credential, r.maxBody, r.audit}
	// Only where there are any, so that an approval given without them still
	// covers the same.
	if r.inspects() {
		permission = append(permission, r.requestHeaders.transform(), r.responseHeaders.transform(), r.maxResponse)
	}
	req.Permission = digestOf(permission)
	return req
}

// approve files the request for an approval, or spends the approved one.
func (d *Decider) approve(ctx context.Context, rules current, op gateway.Operation, r ruling, body [32]byte, verdict gateway.Verdict) (gateway.Verdict, error) {
	operation := d.operation(op, r, body)
	req := asked(rules, r)

	filed, err := d.approvals.Request(ctx, operation, req)
	switch {
	case errors.Is(err, approval.ErrTooManyPending):
		return refuse(CodeApprovalLimit, "too many requests are waiting for approval"), nil
	case err != nil:
		return gateway.Verdict{}, fmt.Errorf("%w: request: %w", ErrApprovals, err)
	}
	pending := refuse(CodeApprovalRequired, reasonApproval)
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
	used, err := d.approvals.Consume(ctx, filed.ID, operation, req)
	switch {
	case errors.Is(err, approval.ErrNotApproved), errors.Is(err, approval.ErrUsed), errors.Is(err, approval.ErrExpired),
		errors.Is(err, approval.ErrInvalidated), errors.Is(err, approval.ErrMismatch):
		return pending, nil
	case err != nil:
		return gateway.Verdict{}, fmt.Errorf("%w: consume: %w", ErrApprovals, err)
	}
	spent = true
	d.flows.commit(key, approvedFlow{
		approval: filed.ID, request: requestDigest(op, r),
		under: spentUnder(used.Requirement, req), use: used.Requirement.Uses - used.UsesLeft, seen: d.clock.Now(),
	})
	return verdict, nil
}

// spentUnder is what a flow is held to have met: the requirement the manager
// stored with the approval, which is never looser in approvers, exclusions or
// strategies than the one asked when it was used. The validity, the uses and
// the permission are those asked at use, which is what a later change is
// measured from.
func spentUnder(stored, asked approval.Requirement) approval.Requirement {
	stored.ValidFor, stored.Uses, stored.Permission = asked.ValidFor, asked.Uses, asked.Permission
	return stored
}

// stillApproved answers a re-decision of a request that needs an approval: it
// goes on only if this flow spent one for the same request and credential, the
// current rules ask for nothing that one does not meet, and it has not been
// withdrawn since. A re-decision may be of a request that has not been sent, so
// this holds for every one.
func (d *Decider) stillApproved(ctx context.Context, rules current, op gateway.Operation, r ruling, verdict gateway.Verdict) (gateway.Verdict, error) {
	unapproved := refuse(CodeApprovalRequired, reasonApproval)
	now := d.clock.Now()
	flow, ok := d.flows.get(flowKey(op), requestDigest(op, r), now)
	if !ok {
		return unapproved, nil
	}
	request, err := d.approvals.Get(ctx, flow.approval)
	if err != nil {
		return gateway.Verdict{}, fmt.Errorf("%w: get: %w", ErrApprovals, err)
	}
	switch request.State {
	case approval.Approved, approval.Used, approval.Expired:
	default:
		return unapproved, nil
	}
	if !satisfies(flow, asked(rules, r), request.ApprovedAt, now) {
		return unapproved, nil
	}
	return verdict, nil
}

// satisfies reports whether what a flow spent still meets what the rules ask
// now: no approver, count or restriction is added, its use and age are still
// within bounds, and no invalidation strategy of either says the change ends
// it. The Manager does the same when an approval is used, but only then.
func satisfies(flow approvedFlow, now approval.Requirement, approvedAt, at time.Time) bool {
	had := flow.under
	for _, want := range now.Steps {
		if !slices.ContainsFunc(had.Steps, func(s approval.Step) bool {
			return s.Approvers == want.Approvers && s.Count >= want.Count
		}) {
			return false
		}
	}
	switch {
	case had.AllowSelfApproval && !now.AllowSelfApproval,
		now.ExcludeOriginator && !had.ExcludeOriginator,
		now.ExcludeOwner && !had.ExcludeOwner,
		now.DistinctApprovers && !had.DistinctApprovers,
		now.MinGroups > had.MinGroups && now.MinGroups > len(had.Steps),
		flow.use > now.Uses,
		now.ValidFor < had.ValidFor && !at.Before(approvedAt.Add(now.ValidFor)):
		return false
	}
	strategies := slices.Concat([]approval.Invalidation{had.Invalidation, now.Invalidation}, had.AlsoInvalidate, now.AlsoInvalidate)
	for _, s := range strategies {
		switch s {
		case approval.InvalidateOnAnyChange:
			if had.Revision != now.Revision {
				return false
			}
		case approval.InvalidateOnChange:
			if had.PolicyDigest != now.PolicyDigest {
				return false
			}
		case approval.InvalidateOnMaterialChange:
			if had.Permission != now.Permission || had.ValidFor != now.ValidFor || had.Uses != now.Uses ||
				had.AllowSelfApproval != now.AllowSelfApproval || had.ExcludeOriginator != now.ExcludeOriginator ||
				had.ExcludeOwner != now.ExcludeOwner || had.DistinctApprovers != now.DistinctApprovers ||
				had.MinGroups != now.MinGroups || !slices.Equal(had.Steps, now.Steps) {
				return false
			}
		case approval.Revalidate:
		}
	}
	return true
}

// operation is what an approver agrees to: what the Decider knows of the request
// and of what the rules do to it and to its response. Of the request headers
// only what the rules set and remove is part of it, not what the client sends.
func (d *Decider) operation(op gateway.Operation, r ruling, body [32]byte) approval.Operation {
	address := net.JoinHostPort(op.Host, strconv.Itoa(int(op.Port)))
	parameters := map[string]any{
		"method": op.Method, "scheme": op.Scheme, "host": op.Host, "port": int(op.Port),
		"path": op.Path, "query": op.Query, "body_sha256": hex.EncodeToString(body[:]),
	}
	if r.credential != "" {
		parameters["credential"] = r.credential
	}
	// An approval of a GET is not one of a WebSocket opened by the same GET.
	if op.Protocol == gateway.ProtocolWebSocket {
		parameters["protocol"] = op.Protocol
	}
	if op.Endpoint != "" {
		parameters["endpoint"] = op.Endpoint
	}
	// Only where there are any, so that an approval given without them still
	// matches.
	if !r.requestHeaders.empty() {
		parameters["request_headers"] = r.requestHeaders.parameters()
	}
	if !r.responseHeaders.empty() {
		parameters["response_headers"] = r.responseHeaders.parameters()
	}
	if r.maxResponse != nil {
		parameters["response_limit"] = *r.maxResponse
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

// requestDigest tells the requests of a flow apart, without the body, together
// with the credential, header transforms and response limit they were approved
// for.
func requestDigest(op gateway.Operation, r ruling) string {
	return digestOf([]any{
		op.Protocol, op.Endpoint, op.Host, op.Port, op.Scheme, op.Method, op.Path, op.Query,
		r.credential, r.requestHeaders.transform(), r.responseHeaders.transform(), r.maxResponse,
	})
}
