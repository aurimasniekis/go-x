package egress

import (
	"context"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// connect decides a CONNECT: refused, inspected or tunneled.
//
// A connection that will be inspected is asked of the guard layers only, since
// a grant may depend on the request. A tunnel needs every layer.
func (d *Decider) connect(ctx context.Context, rules current, op gateway.Operation) (gateway.Verdict, error) {
	in := d.input(ActionConnect, op.Identity, op.Host, op.Port)
	guards, err := d.judge(ctx, rules, in, true)
	if err != nil {
		return gateway.Verdict{}, err
	}
	if guards.effect == policy.EffectDeny {
		return denied(guards), nil
	}
	full, fullErr := d.judge(ctx, rules, in, false)
	// Where the connection could be tunneled, the grants have a say in it, and
	// a failure among them refuses. A connection that is inspected whatever
	// they say is left to the decisions on its requests.
	if fullErr != nil && (!op.WillInspect || tlsConflict(fullErr) || ctx.Err() != nil) {
		return gateway.Verdict{}, fullErr
	}
	granted := fullErr == nil && full.effect != policy.EffectDeny
	want := guards.demand
	if granted {
		want = full.demand
	}

	tunnel := false
	switch {
	case op.WillInspect:
		if want == demandPassthrough {
			return refuse(CodeTLSMode, "this host cannot be tunneled here"), nil
		}
	case d.mode == gateway.TLSPassthrough:
		if want == demandInspect {
			return refuse(CodeTLSMode, "this host must be inspected"), nil
		}
		tunnel = true
	case d.mode == gateway.TLSDisabled:
		if want != demandPassthrough {
			return refuse(CodeTLSMode, "interception is disabled"), nil
		}
		tunnel = true
	default:
		tunnel = want == demandPassthrough
	}
	if !tunnel {
		return gateway.Verdict{Allow: true, AuditRequired: guards.audit}, nil
	}

	switch {
	case full.effect == policy.EffectDeny:
		return denied(full), nil
	case full.effect != policy.EffectAllow || full.credential != "" || len(full.approvals) > 0 || full.maxBody != nil ||
		full.inspects():
		rules.record.refusedTunnel(full.blocker)
		return refuse(CodeTunnel, "a rule for this host cannot be carried out in a tunnel"), nil
	}
	inside, err := d.looksInside(ctx, rules, in)
	if err != nil {
		return gateway.Verdict{}, err
	}
	if inside != nil {
		// The client is told no names of layers, policies or rules.
		rules.record.refusedTunnel(inside)
		return refuse(CodeTunnel, "a rule for this host has to see the request"), nil
	}
	return gateway.Verdict{Allow: true, Passthrough: true, AuditRequired: full.audit}, nil
}
