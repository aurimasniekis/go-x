package egress

import (
	"context"
	"errors"
	"fmt"
	"strings"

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

// conflictingDemands is [Explanation.Conflict].
const conflictingDemands = "the rules demand both inspection and passthrough"

// Explanation says how a [Decider] comes to its answer for an operation or a
// name lookup.
type Explanation struct {
	// Verdict is what [Decider.Decide] answers; the zero Verdict, which
	// refuses, when it answers with an error, and for a lookup. Where Conflict
	// is set it is a refusal with [CodeTLSMode].
	Verdict gateway.Verdict
	// Resolution is what [Decider.Resolve] answers, for [Decider.ExplainResolve].
	Resolution Resolution
	// Evaluations are the evaluations that were made, in order. A CONNECT
	// takes several: the guard layers alone, every layer and, before a tunnel,
	// each grant policy on its own without the request.
	Evaluations []Evaluation
	// Blocker is the rule that stands against a tunnel refused with
	// [CodeTunnel], or against a lookup that a rule would allow or hold for an
	// approval if a lookup could carry out what it asks. It is nil otherwise:
	// what denies is in Rules, and nothing there means that nothing allows.
	// Where several rules block, it names one.
	Blocker *Blocker
	// Tunnel is Blocker in words, for a refused tunnel, and "" otherwise.
	// Verdict.Reason, which the client sees, names no layer, policy or rule.
	Tunnel string
	// Conflict is set when the rules demand both inspection and passthrough
	// (two [ObligationTLS] modes). Decide and Resolve answer that with an error
	// wrapping [ErrIndeterminate]; Explain and ExplainResolve report the
	// refusal here and return no error. Rules names the rules that matched.
	Conflict string
}

// Blocker names a rule that keeps a tunnel or a name lookup from being
// allowed.
type Blocker struct {
	Document string // [DocumentRules] or [DocumentEmergency]
	// Layer, Policy and Rule name it. Rule is "" for the default of the
	// policy, and all three are "" if the rules failed and no rule is named.
	Layer, Policy, Rule string
	// Failed says that the rule could not be evaluated without the request,
	// which a tunnel does not show.
	Failed bool
	// RuleOrder says that the order of conditions is why it failed: the rule
	// reads request before a condition that does not hold here, such as a test
	// of destination.host. With that condition first, this rule would not fail;
	// another rule may still block. Only conditions joined with && (or "and")
	// at the top of the expression are looked at.
	RuleOrder bool
	// Needs are the obligation types of the rule, and "require_approval" for
	// its effect, that neither a tunnel nor a lookup can carry out. It is nil
	// for a rule that has to see the request for another reason.
	Needs []string
}

// String says in words why the rule blocks. It holds names of rules and
// obligation types, and no value that a rule read.
func (b Blocker) String() string {
	if b.Policy == "" {
		return "the rules cannot be evaluated without the request"
	}
	rule := "the default"
	if b.Rule != "" {
		rule = fmt.Sprintf("rule %q", b.Rule)
	}
	where := fmt.Sprintf("%s of policy %q in layer %q", rule, b.Policy, b.Layer)
	if b.Document == DocumentEmergency {
		where += " of the emergency document"
	}
	switch {
	case b.RuleOrder:
		return where + " cannot be evaluated without the request, and the order of its conditions is why: " +
			"it reads request before a condition that does not hold here. Put the host test first, or whichever " +
			"condition rules this out: conditions are read left to right"
	case b.Failed:
		return where + " cannot be evaluated without the request"
	case len(b.Needs) > 0:
		return where + " applies to this host and asks for " + strings.Join(b.Needs, ", ") +
			", which needs an inspected request"
	}
	return where + " applies to this host and has to see the request"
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
	blocker     *Blocker
	tunnel      string
	revision    string
}

func (r *recorder) refusedTunnel(b *Blocker) {
	if r != nil && b != nil {
		r.blocker, r.tunnel = b, b.String()
	}
}

func (r *recorder) refusedLookup(b *Blocker) {
	if r != nil {
		r.blocker = b
	}
}

// explanation is what was recorded, with a conflict of demands turned from an
// error into a refusal.
func (r *recorder) explanation(err error) (Explanation, error) {
	e := Explanation{Evaluations: r.evaluations, Blocker: r.blocker, Tunnel: r.tunnel}
	if demandsConflict(err) {
		e.Conflict, err = conflictingDemands, nil
	}
	return e, err
}

// demandsConflict reports two tls.mode demands, of one document or of both.
func demandsConflict(err error) bool { return tlsConflict(err) || errors.Is(err, errTLSDemands) }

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
// FlowID and BodyDigest; see [Decider.ConnectOperation] and
// [RequestOperation]. Errors are those of Decide, except that rules demanding
// both inspection and passthrough are a refusal (see [Explanation.Conflict]);
// with an error the Explanation holds what had been evaluated.
//
// The traces hold the values the rules read, among them the query of the
// request, as the workload sent it, and the attributes of the identity. The
// Decider holds no credential values, only references to them. Show an
// Explanation to operators, not to the workload.
func (d *Decider) Explain(ctx context.Context, op gateway.Operation) (Explanation, error) {
	if err := ctx.Err(); err != nil {
		return Explanation{}, fmt.Errorf("egress: explain: %w", err)
	}
	if op.FlowID == "" && isRequest(op) {
		op.FlowID = "explain"
	}
	record := &recorder{}
	verdict, err := d.decide(ctx, op, true, record)
	e, err := record.explanation(err)
	if e.Conflict != "" {
		verdict = refuse(CodeTLSMode, e.Conflict)
		verdict.Revision = record.revision
	}
	e.Verdict = verdict
	return e, err
}

// ExplainResolve is [Decider.Explain] for a name lookup: it answers what
// [Decider.Resolve] would answer, by the same code over the current rules, and
// says which rules it asked. Resolution has the answer and Verdict stays zero.
// It has no side effects. Errors are those of Resolve, except that rules
// demanding both inspection and passthrough are a refusal (see
// [Explanation.Conflict]).
//
// The traces hold the attributes of the identity that the rules read. Show
// them to operators, not to the workload.
func (d *Decider) ExplainResolve(ctx context.Context, id gateway.Identity, name string) (Explanation, error) {
	if err := ctx.Err(); err != nil {
		return Explanation{}, fmt.Errorf("egress: explain: %w", err)
	}
	record := &recorder{}
	resolution, err := d.resolve(ctx, id, name, record)
	e, err := record.explanation(err)
	e.Resolution = resolution
	return e, err
}
