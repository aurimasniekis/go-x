package policy

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/exprvm"
)

type evalConfig struct{ at time.Time }

// EvalOption changes one Evaluate or Explain call.
type EvalOption func(*evalConfig)

// At sets "now" for one call, to replay a recorded input.
func At(t time.Time) EvalOption { return func(c *evalConfig) { c.at = t } }

// Evaluate decides one input: a struct, a pointer to one, or a map with string
// keys, matching the schema of the program.
//
// A nil error means the decision is usable; whether the operation may run is
// still the answer of Permit. On error the decision is the zero Decision,
// which permits nothing: ErrInvalidInput, ErrIndeterminate, or the context's
// error. The context is checked between rules; one expression is never
// interrupted.
func (p *Program) Evaluate(ctx context.Context, input any, opts ...EvalOption) (Decision, error) {
	return p.run(ctx, input, opts, nil)
}

// outcome of a policy or layer. The values up to deny are those of Effect.
type outcome uint8

const (
	outNone          = outcome(EffectNone)
	outAllow         = outcome(EffectAllow)
	outApproval      = outcome(EffectRequireApproval)
	outDeny          = outcome(EffectDeny)
	outIndeterminate = outDeny + 1
)

func (o outcome) String() string {
	if o == outIndeterminate {
		return "indeterminate"
	}
	return Effect(o).String()
}

// combine is deny_overrides over outcomes: deny, else indeterminate, else the
// most restrictive.
func combine(a, b outcome) outcome {
	if a == outDeny || b == outDeny {
		return outDeny
	}
	return max(a, b)
}

// match is a rule that matched, with its typed result if it has one.
type match struct {
	rule   *compiledRule
	result Result
}

type evaluation struct {
	program  *Program
	vars     map[string]any
	failures []*EvalError
	trace    *tracer // nil for Evaluate
}

type policyResult struct {
	policy  *compiledPolicy
	layer   string
	outcome outcome
	matched []match
	failure error // why the outcome is indeterminate
}

func (p *Program) run(ctx context.Context, input any, opts []EvalOption, tr *tracer) (d Decision, err error) {
	if p == nil || p.engine == nil {
		return Decision{}, fmt.Errorf("%w: program was not compiled", ErrInvalidPolicy)
	}
	e := p.engine
	var cfg evalConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	ev := evaluation{program: p, trace: tr}
	var start time.Time
	if e.observer != nil || tr != nil {
		start = e.now()
	}
	defer func() {
		if e.observer == nil && tr == nil {
			return
		}
		took := e.now().Sub(start)
		if tr != nil {
			tr.finish(p.revision, d, err, took)
		}
		if e.observer != nil {
			e.observer(ctx, Evaluation{Revision: p.revision, Effect: d.Effect, Err: err, Failures: ev.failures, Duration: took})
		}
	}()
	if err := ctx.Err(); err != nil {
		return Decision{}, fmt.Errorf("policy: %w", err)
	}
	data, err := p.convert(input)
	if err != nil {
		return Decision{}, err
	}
	now := cfg.at
	if now.IsZero() {
		now = e.now()
	}
	ev.vars = exprvm.Variables(data, nil, now.UTC())
	if tr != nil {
		tr.input, tr.schema, tr.now = data, p.schema, now.UTC()
		tr.clock = e.now
	}
	return ev.decide(ctx)
}

func (p *Program) convert(input any) (map[string]any, error) {
	c := converter{limits: p.limits}
	v, err := c.value(reflect.ValueOf(input), p.schema, nil, 0)
	if err != nil {
		return nil, err
	}
	data, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: input is not an object", ErrInvalidInput)
	}
	return data, nil
}

func (ev *evaluation) decide(ctx context.Context) (Decision, error) {
	p := ev.program
	var all []policyResult
	grant, guard := outNone, outNone
	decided := false
	matched := false
	for _, l := range p.layers {
		ev.trace.layer(l.name, l.mode)
		layer := outNone
		for _, cp := range l.policies {
			r, err := ev.policy(ctx, l.name, cp, decided)
			if err != nil {
				return Decision{}, err
			}
			all = append(all, r)
			matched = matched || len(r.matched) > 0 || r.failure != nil
			layer = combine(layer, r.outcome)
			// Nothing can change a deny. Typed sets have no effects.
			decided = decided || r.outcome == outDeny
		}
		ev.trace.layerOutcome(layer)
		if l.mode == Grant {
			grant = combine(grant, layer)
		} else {
			guard = combine(guard, layer)
		}
	}
	if p.typed {
		return ev.typedDecision(all)
	}

	final := combine(grant, guard)
	// Guards only restrict: without an allow or approval from a grant layer
	// nothing is permitted.
	noGrant := grant == outNone
	if final != outDeny && final != outIndeterminate && noGrant {
		final = outDeny
	}
	d := Decision{Effect: Effect(final), Revision: p.revision}
	switch final {
	case outNone, outAllow, outApproval:
	case outIndeterminate:
		for _, r := range all {
			if r.failure != nil {
				return Decision{}, fmt.Errorf("%w: %w", ErrIndeterminate, r.failure)
			}
		}
		return Decision{}, ErrIndeterminate
	case outDeny:
		for _, r := range all {
			if r.outcome != outDeny {
				continue
			}
			for _, m := range r.matched {
				if m.rule.effect == EffectDeny {
					d.Reasons = append(d.Reasons, reason(r, m.rule))
				}
			}
		}
		if len(d.Reasons) == 0 {
			text := ReasonNoGrant
			if !matched {
				text = ReasonNoMatch
			}
			d.Reasons = []Reason{{Effect: EffectDeny, Text: text}}
		}
		return d, nil
	}
	if err := ev.obligations(&d, all); err != nil {
		return Decision{}, err
	}
	return d, nil
}

func reason(r policyResult, rule *compiledRule) Reason {
	return Reason{Layer: r.layer, Policy: r.policy.id, PolicyDigest: r.policy.digest, Rule: rule.id, Effect: rule.effect, Text: rule.reason}
}

// obligations adds those of every rule that took part in an allow or approval:
// matched rules no stricter than the result of their own policy.
func (ev *evaluation) obligations(d *Decision, all []policyResult) error {
	single := map[string]string{}
	for _, r := range all {
		if r.outcome != outAllow && r.outcome != outApproval {
			continue
		}
		for _, m := range r.matched {
			if outcome(m.rule.effect) > r.outcome {
				continue
			}
			d.Reasons = append(d.Reasons, reason(r, m.rule))
			for _, o := range m.rule.obligations {
				if o.merge == Single {
					key, seen := single[o.Type]
					if seen {
						if key != o.key {
							conflict := &ConflictError{Type: o.Type}
							ev.trace.conflict(conflict.Error())
							return fmt.Errorf("%w: %w", ErrIndeterminate, conflict)
						}
						continue
					}
					single[o.Type] = o.key
				}
				d.Obligations = append(d.Obligations, copyObligation(o.Obligation))
			}
			for _, a := range m.rule.advice {
				d.Advice = append(d.Advice, copyObligation(a))
			}
		}
	}
	return nil
}

func copyObligation(o Obligation) Obligation {
	o.Parameters = copyMap(o.Parameters)
	return o
}

func copyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out, _ := copyValue(m).(map[string]any)
	return out
}

func copyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = copyValue(item)
		}
		return out
	case []any:
		out := slices.Clone(x)
		for i, item := range out {
			out[i] = copyValue(item)
		}
		return out
	default:
		return x
	}
}

func (ev *evaluation) typedDecision(all []policyResult) (Decision, error) {
	d := Decision{Revision: ev.program.revision}
	for _, r := range all {
		if r.outcome == outIndeterminate {
			return Decision{}, fmt.Errorf("%w: %w", ErrIndeterminate, r.failure)
		}
		for _, m := range r.matched {
			d.Results = append(d.Results, m.result)
			d.Reasons = append(d.Reasons, reason(r, m.rule))
		}
	}
	if len(d.Reasons) == 0 {
		d.Reasons = []Reason{{Text: ReasonNoMatch}}
	}
	return d, nil
}

// policy evaluates one policy. Its error is the context's.
func (ev *evaluation) policy(ctx context.Context, layer string, cp *compiledPolicy, decided bool) (policyResult, error) {
	r := policyResult{policy: cp, layer: layer}
	ev.trace.policy(cp)
	defer func() { ev.trace.policyDone(r.outcome) }()
	switch {
	case cp.disabled:
		ev.trace.skipAll(cp.rules, SkipDisabled)
		return r, nil
	case decided:
		ev.trace.skipAll(cp.rules, SkipDecided)
		return r, nil
	}
	ev.vars[exprvm.ParamsName] = cp.params
	var denied, approval, allowed bool
	stop := "" // why the remaining rules are skipped
	priority := 0
	for i, rule := range cp.rules {
		if cp.strategy == HighestPriority && stop == "" && (len(r.matched) > 0 || r.failure != nil) && rule.priority < priority {
			stop = SkipPriority
		}
		if rule.disabled {
			ev.trace.skip(rule, SkipDisabled)
			continue
		}
		if stop != "" {
			ev.trace.skip(rule, stop)
			continue
		}
		if err := ctx.Err(); err != nil {
			return r, fmt.Errorf("policy: %w", err)
		}
		m, ok, failure := ev.rule(layer, cp.id, cp.rules[i])
		if failure != nil {
			r.failure = failure
			priority = rule.priority
			if cp.strategy == FirstApplicable {
				stop = SkipDecided
			}
			continue
		}
		if !ok {
			continue
		}
		r.matched = append(r.matched, m)
		priority = rule.priority
		switch rule.effect {
		case EffectDeny:
			denied = true
		case EffectRequireApproval:
			approval = true
		case EffectAllow:
			allowed = true
		case EffectNone:
		}
		if cp.strategy == FirstApplicable || rule.effect == EffectDeny && cp.strategy != AllowOverrides {
			stop = SkipDecided
		}
	}

	failed := r.failure != nil
	switch {
	case ev.program.typed:
		if !failed && cp.strategy == HighestPriority && len(r.matched) > 1 {
			f := &EvalError{Layer: layer, Policy: cp.id, Rule: r.matched[1].rule.id, Field: "result", Reason: "two rules of equal priority matched"}
			ev.failures = append(ev.failures, f)
			r.failure, failed = f, true
		}
		if failed {
			r.outcome, r.matched = outIndeterminate, nil
		}
	case cp.strategy == AllowOverrides && allowed:
		r.outcome = outAllow
	case cp.strategy == AllowOverrides && failed:
		r.outcome = outIndeterminate
	case cp.strategy == AllowOverrides && approval:
		r.outcome = outApproval
	case denied:
		r.outcome = outDeny
	case failed:
		r.outcome = outIndeterminate
	case approval:
		r.outcome = outApproval
	case allowed:
		r.outcome = outAllow
	}
	ev.trace.beforeDefault(r.outcome)

	if r.outcome == outNone && len(r.matched) == 0 && cp.fallback != nil {
		m, _, failure := ev.rule(layer, cp.id, cp.fallback)
		if failure != nil {
			r.outcome, r.failure = outIndeterminate, failure
			return r, nil
		}
		r.matched = []match{m}
		r.outcome = outcome(cp.fallback.effect)
	}
	return r, nil
}

// rule runs one condition and, if it holds, builds the typed result.
func (ev *evaluation) rule(layer, policyID string, rule *compiledRule) (m match, ok bool, failure *EvalError) {
	done := ev.trace.start(rule)
	defer func() {
		if failure != nil {
			ev.failures = append(ev.failures, failure)
		}
		done(ok, failure)
	}()
	fail := func(field, why string, err error) *EvalError {
		f := &EvalError{Layer: layer, Policy: policyID, Rule: rule.id, Field: field, Reason: why}
		if re, ok := errors.AsType[*exprvm.RunError](err); ok {
			f.Line, f.Column, f.Attribute = re.Line, re.Column, re.Missing
			f.Reason = "evaluation failed"
			if re.Missing != "" {
				f.Reason = "missing attribute " + re.Missing
			}
		}
		return f
	}
	if rule.when != nil {
		out, err := rule.when.Run(ev.vars)
		if err != nil {
			return m, false, fail("when", "", err)
		}
		holds, isBool := out.(bool)
		if !isBool {
			return m, false, fail("when", "the condition is not a bool", nil)
		}
		if !holds {
			return m, false, nil
		}
	}
	m.rule = rule
	if rule.typ == "" {
		return m, true, nil
	}
	params := copyMap(rule.params)
	if params == nil {
		params = map[string]any{}
	}
	for _, c := range rule.compute {
		out, err := c.expr.Run(ev.vars)
		if err != nil {
			return m, false, fail("compute."+c.name, "", err)
		}
		if out == nil {
			return m, false, fail("compute."+c.name, "the value is nil", nil)
		}
		params[c.name] = out
	}
	conv := converter{limits: ev.program.limits}
	v, err := conv.value(reflect.ValueOf(params), rule.schema, nil, 0)
	if err != nil {
		return m, false, fail("result", fmt.Sprintf("parameters do not match type %q", rule.typ), nil)
	}
	converted, _ := v.(map[string]any)
	if len(converted) == 0 {
		converted = nil
	}
	m.result = Result{Type: rule.typ, Parameters: converted}
	return m, true, nil
}
