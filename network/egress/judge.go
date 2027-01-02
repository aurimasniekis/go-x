package egress

import (
	"context"
	"errors"
	"fmt"
	"slices"

	policy "github.com/aurimasniekis/go-x/policy/core"
)

// current is the rules one decision is made with.
type current struct {
	main, emergency *Rules

	fresh  [2]freshness // of main and emergency
	record *recorder    // of an Explain; nil for a decision
}

// revision names both sets.
func (c current) revision() string { return c.main.revision + "+" + c.emergency.revision }

// ruling is what the rules say about one input. The effect is allow,
// require_approval or deny, and the terms are empty for a denial.
type ruling struct {
	terms

	effect  policy.Effect
	reason  string // of a denial; fixed text from a policy, or ""
	digests []string
	blocker *Blocker // the first rule that a tunnel or lookup cannot carry out; only with a recorder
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
	for i, prog := range []*policy.Program{main, rules.emergency.guards} {
		decision, err := d.evaluate(ctx, rules.record, i == 1, prog, in)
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
		if rules.record != nil && out.blocker == nil {
			out.blocker = demanding([]*Rules{rules.main, rules.emergency}[i], decision.Reasons)
		}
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

// demanding names the first rule among those that made a decision which asks
// for something that neither a tunnel nor a lookup can carry out.
func demanding(set *Rules, reasons []policy.Reason) *Blocker {
	for _, r := range reasons {
		if info := set.rules[ruleKey{r.Layer, r.Policy, r.Rule}]; len(info.needs) > 0 {
			b := set.blocker(r.Layer, r.Policy, r.Rule)
			b.Needs = slices.Clone(info.needs)
			return b
		}
	}
	return nil
}

// blocker names a rule of the set.
func (r *Rules) blocker(layer, policy, rule string) *Blocker {
	document := DocumentRules
	if r.emergency {
		document = DocumentEmergency
	}
	return &Blocker{Document: document, Layer: layer, Policy: policy, Rule: rule}
}

// looksInside says why the host of in cannot be tunneled: a rule would have to
// see the request. It evaluates in as a request whose content is absent, and
// refuses when a rule fails for that, or a rule that applies asks for anything
// a tunnel cannot carry out. found is the rule that stands against the tunnel,
// and nil if there is none.
func (d *Decider) looksInside(ctx context.Context, rules current, in Input) (found *Blocker, _ error) {
	in.Action, in.Request = ActionRequest, nil
	// The guards, and each grant policy on its own: in one evaluation a denial
	// ends the asking, and which policies are then left out depends on their
	// order.
	for i, set := range []*Rules{rules.main, rules.emergency} {
		for _, prog := range append([]*policy.Program{set.guards}, set.grants...) {
			_, trace, err := prog.Explain(ctx, in, policy.At(d.clock.Now()))
			rules.record.add(i == 1, in.Action, trace)
			if err != nil && ctx.Err() != nil {
				return nil, fmt.Errorf("%w: %w", ErrIndeterminate, err)
			}
			rule := needsContent(set, trace)
			if rule == nil && err != nil {
				// No rule is named as failed; refuse all the same.
				rule = set.blocker("", "", "")
				rule.Failed = true
			}
			if rule != nil {
				if rules.record != nil && rule.Failed {
					rule.RuleOrder = d.orderOnly(ctx, set, *rule, in)
				}
				return rule, nil
			}
		}
	}
	return nil, nil //nolint:nilnil // no rule stands against the tunnel
}

// orderOnly reports a failed rule whose conditions behind the first that reads
// request do not hold for in. It is for an explanation only.
func (d *Decider) orderOnly(ctx context.Context, set *Rules, b Blocker, in Input) bool {
	later := set.rules[ruleKey{b.Layer, b.Policy, b.Rule}].later
	if later == nil {
		return false
	}
	decision, err := later.Evaluate(ctx, in, policy.At(d.clock.Now()))
	return err == nil && decision.Effect != policy.EffectAllow
}

// needsContent returns the first rule that failed, and without one the first
// that asks for the request.
func needsContent(rules *Rules, trace *policy.Trace) *Blocker {
	if trace == nil {
		return nil
	}
	var applies *Blocker
	for _, l := range trace.Layers {
		for _, p := range l.Policies {
			for _, r := range p.Rules {
				switch r.State {
				case policy.StateFailed:
					b := rules.blocker(l.Name, p.ID, r.ID)
					b.Failed = true
					return b
				case policy.StateMatched:
				default:
					continue
				}
				if applies != nil {
					continue
				}
				info, known := rules.rules[ruleKey{l.Name, p.ID, r.ID}]
				switch {
				case !known, info.needsContent, info.effect == policy.EffectRequireApproval,
					// A default of a grant policy is not a rule about this
					// host: it is what every policy says of what it does not
					// list.
					info.effect == policy.EffectDeny && (r.ID != "" || info.mode == policy.Guard):
					applies = rules.blocker(l.Name, p.ID, r.ID)
					applies.Needs = slices.Clone(info.needs)
				}
			}
		}
	}
	return applies
}
