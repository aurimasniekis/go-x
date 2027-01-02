package egress

import (
	"context"
	"fmt"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// The values of [Evaluation.Document].
const (
	// DocumentRules is the rule set of the identity.
	DocumentRules = "rules"
	// DocumentEmergency is the emergency document.
	DocumentEmergency = "emergency"
)

// Explanation says how a [Decider] comes to its answer for an operation.
type Explanation struct {
	// Verdict is what [Decider.Decide] answers; the zero Verdict, which
	// refuses, when it answers with an error.
	Verdict gateway.Verdict
	// Evaluations are the evaluations that were made, in order. A CONNECT
	// takes several: the guard layers alone, every layer and, before a tunnel,
	// each grant policy on its own without the request.
	Evaluations []Evaluation
	// Tunnel says, for a tunnel refused because a rule would have to see the
	// request, which layer, policy and rule that is, and mentions the order of
	// conditions if the rule failed. It is "" otherwise. Verdict.Reason, which
	// the client sees, names none of them.
	Tunnel string
}

// Evaluation is one evaluation of one rule set.
type Evaluation struct {
	Document string // [DocumentRules] or [DocumentEmergency]
	Action   string // the action attribute it was made with
	// Trace names every layer, policy and rule with its state, and the values
	// each rule read.
	Trace *policy.Trace
}

// Rule is a rule, or the default of a policy, that matched or failed.
type Rule struct {
	Document, Action    string
	Layer, Policy, Rule string // Rule "" is the default of the policy
	State               string // policy.StateMatched or policy.StateFailed
	Effect              policy.Effect
	Error               string // why it failed
}

// Rules returns the rules of all evaluations that matched or failed: those that
// decided. The refusal of a denied operation comes from the ones with the
// effect deny, and of an indeterminate one from those that failed.
func (e Explanation) Rules() []Rule {
	var out []Rule
	for _, v := range e.Evaluations {
		for _, l := range v.Trace.Layers {
			for _, p := range l.Policies {
				for _, r := range p.Rules {
					if r.State == policy.StateMatched || r.State == policy.StateFailed {
						out = append(out, Rule{
							Document: v.Document, Action: v.Action, Layer: l.Name, Policy: p.ID, Rule: r.ID,
							State: r.State, Effect: r.Effect, Error: r.Error,
						})
					}
				}
			}
		}
	}
	return out
}

// recorder keeps the evaluations of an Explain. A nil one keeps nothing.
type recorder struct {
	evaluations []Evaluation
	tunnel      string
}

func (r *recorder) refusedTunnel(why string) {
	if r != nil {
		r.tunnel = why
	}
}

func (r *recorder) add(emergency bool, action string, trace *policy.Trace) {
	if r == nil || trace == nil {
		return
	}
	document := DocumentRules
	if emergency {
		document = DocumentEmergency
	}
	// The stand-in for the grants is no rule of anybody's.
	kept := *trace
	kept.Layers = nil
	for _, l := range trace.Layers {
		if l.Name != synthetic {
			kept.Layers = append(kept.Layers, l)
		}
	}
	r.evaluations = append(r.evaluations, Evaluation{Document: document, Action: action, Trace: &kept})
}

// evaluate is one evaluation, with its trace kept for an explanation.
func (d *Decider) evaluate(ctx context.Context, record *recorder, emergency bool, prog *policy.Program, in Input) (policy.Decision, error) {
	at := policy.At(d.clock.Now())
	if record == nil {
		return prog.Evaluate(ctx, in, at)
	}
	decision, trace, err := prog.Explain(ctx, in, at)
	record.add(emergency, in.Action, trace)
	return decision, err
}

// Explain answers what [Decider.Decide] would answer a first decision of op,
// by the same code over the current rules, and says which rules it asked. It
// has no side effects: no approval is filed, looked up or spent, and nothing is
// remembered. The Decider records no audit events in any case.
//
// It differs from Decide in what only approvals and the body can tell: an
// operation that needs an approval is answered with [CodeApprovalRequired] and
// no approval ID, also when one has been given, and the body is not read, so
// [CodeBodyTooLarge] is not answered. op needs what Decide needs, except
// FlowID and BodyDigest. Errors are those of Decide; the Explanation then holds
// what had been evaluated.
//
// The traces hold the values the rules read, among them the query of the
// request and the attributes of the identity. Show them to operators, not to
// the workload.
func (d *Decider) Explain(ctx context.Context, op gateway.Operation) (Explanation, error) {
	if err := ctx.Err(); err != nil {
		return Explanation{}, fmt.Errorf("egress: explain: %w", err)
	}
	if op.FlowID == "" && isRequest(op) {
		op.FlowID = "explain"
	}
	record := &recorder{}
	verdict, err := d.decide(ctx, op, true, record)
	return Explanation{Verdict: verdict, Evaluations: record.evaluations, Tunnel: record.tunnel}, err
}
