package egress

import (
	"context"
	"errors"
	"fmt"

	policy "github.com/aurimasniekis/go-x/policy/core"
)

// current is the rules one decision is made with.
type current struct{ main, emergency *Rules }

// revision names both sets.
func (c current) revision() string { return c.main.revision + "+" + c.emergency.revision }

// ruling is what the rules say about one input. The effect is allow,
// require_approval or deny, and the terms are empty for a denial.
type ruling struct {
	terms

	effect  policy.Effect
	reason  string // of a denial; fixed text from a policy, or ""
	digests []string
}

// judge asks the main program and the emergency document. With guardsOnly the
// grants of the main set are not asked.
func (d *Decider) judge(ctx context.Context, rules current, in Input, guardsOnly bool) (ruling, error) {
	main := rules.main.full
	if guardsOnly {
		main = rules.main.guards
	}
	out := ruling{effect: policy.EffectAllow}
	var obligations []policy.Obligation
	for _, prog := range []*policy.Program{main, rules.emergency.guards} {
		decision, err := prog.Evaluate(ctx, in, policy.At(d.clock.Now()))
		if err != nil {
			return ruling{}, fmt.Errorf("%w: %w", ErrIndeterminate, err)
		}
		effect := decision.Effect
		if effect != policy.EffectAllow && effect != policy.EffectRequireApproval {
			effect = policy.EffectDeny
		}
		out.effect = max(out.effect, effect)
		for _, r := range decision.Reasons {
			if r.Effect == policy.EffectDeny && r.Policy != "" && out.reason == "" {
				out.reason = r.Text
			}
			if r.PolicyDigest != "" && r.Policy != synthetic {
				out.digests = append(out.digests, r.PolicyDigest)
			}
		}
		obligations = append(obligations, decision.Obligations...)
	}
	if out.effect == policy.EffectDeny {
		return out, nil
	}
	for _, o := range obligations {
		if err := out.add(o); err != nil {
			return ruling{}, fmt.Errorf("%w: %w", ErrIndeterminate, err)
		}
	}
	return out, nil
}

// tlsConflict reports rules that demand both inspection and passthrough.
func tlsConflict(err error) bool {
	conflict, ok := errors.AsType[*policy.ConflictError](err)
	return ok && conflict.Type == ObligationTLS
}

// looksInside says why the host of in cannot be tunneled: a rule would have to
// see the request. It evaluates in as a request whose content is absent, and
// refuses when a rule fails for that, or a rule that applies asks for anything
// a tunnel cannot carry out.
func (d *Decider) looksInside(ctx context.Context, rules current, in Input) (bool, error) {
	in.Action, in.Request = ActionRequest, nil
	// The guards, and each grant policy on its own: in one evaluation a denial
	// ends the asking, and which policies are then left out depends on their
	// order.
	for _, set := range []*Rules{rules.main, rules.emergency} {
		for _, prog := range append([]*policy.Program{set.guards}, set.grants...) {
			_, trace, err := prog.Explain(ctx, in, policy.At(d.clock.Now()))
			if err != nil {
				if ctx.Err() != nil {
					return true, fmt.Errorf("%w: %w", ErrIndeterminate, err)
				}
				return true, nil
			}
			if needsContent(set, trace) {
				return true, nil
			}
		}
	}
	return false, nil
}

func needsContent(rules *Rules, trace *policy.Trace) bool {
	for _, l := range trace.Layers {
		for _, p := range l.Policies {
			for _, r := range p.Rules {
				switch r.State {
				case policy.StateFailed:
					return true
				case policy.StateMatched:
				default:
					continue
				}
				info, known := rules.rules[ruleKey{l.Name, p.ID, r.ID}]
				switch {
				case !known, info.needsContent, info.effect == policy.EffectRequireApproval:
					return true
				case info.effect == policy.EffectDeny && (r.ID != "" || info.mode == policy.Guard):
					// A default of a grant policy is not a rule about this
					// host: it is what every policy says of what it does not
					// list.
					return true
				}
			}
		}
	}
	return false
}
