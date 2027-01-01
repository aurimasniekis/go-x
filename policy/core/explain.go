package policy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/printable"
)

// The states of a rule in a trace.
const (
	StateMatched    = "matched"
	StateNotMatched = "not_matched"
	StateFailed     = "failed"
	StateSkipped    = "skipped"
)

// The reasons a rule was skipped.
const (
	SkipDisabled = "disabled"        // the rule or its policy is disabled
	SkipDecided  = "already_decided" // an earlier rule or policy decided
	SkipPriority = "lower_priority"  // a higher priority decided
)

// Redacted stands for a sensitive value in a trace.
const Redacted = "[redacted]"

// Trace says how a decision was reached. Its outcomes are "none", "allow",
// "require_approval", "deny" or "indeterminate". It encodes to JSON.
type Trace struct {
	Revision  string       `json:"revision"`
	Effect    Effect       `json:"effect"`
	Error     string       `json:"error,omitempty"`
	Layers    []LayerTrace `json:"layers,omitempty"`
	Conflicts []string     `json:"conflicts,omitempty"`
	Nanos     int64        `json:"duration_ns"` // how long it took
}

// LayerTrace is one layer of a Trace.
type LayerTrace struct {
	Name     string        `json:"name"`
	Mode     Mode          `json:"mode"`
	Outcome  string        `json:"outcome,omitempty"`
	Policies []PolicyTrace `json:"policies,omitempty"`
}

// PolicyTrace is one policy of a Trace.
type PolicyTrace struct { //nolint:revive // parallels LayerTrace and RuleTrace
	ID       string   `json:"id"`
	Strategy Strategy `json:"strategy"`
	Disabled bool     `json:"disabled,omitzero"`
	// Rules of the policy in evaluation order, and its default (ID "") if it
	// was used.
	Rules []RuleTrace `json:"rules,omitempty"`
	// Matched is the outcome of the rules, Outcome the one after the default.
	Matched     string `json:"matched,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	DefaultUsed bool   `json:"default_used,omitzero"`
}

// RuleTrace is one rule of a Trace.
type RuleTrace struct {
	ID         string      `json:"id,omitempty"`
	State      string      `json:"state"`
	Skip       string      `json:"skip,omitempty"`
	Effect     Effect      `json:"effect,omitzero"`
	Type       string      `json:"type,omitempty"`
	Attributes []Attribute `json:"attributes,omitempty"`
	Error      string      `json:"error,omitempty"`
	Nanos      int64       `json:"duration_ns,omitzero"`
}

// Attribute is a value a rule can read. The value of a field the schema marks
// Sensitive, or below one, is Redacted.
type Attribute struct {
	Path    string `json:"path"`
	Value   any    `json:"value,omitempty"`
	Missing bool   `json:"missing,omitzero"`
}

// Explain is Evaluate that also says how the decision was reached. It runs the
// same code, so the two agree for the same input and time. The trace is never
// nil. It holds input values, except sensitive ones; values of
// sub-expressions are not recorded.
func (p *Program) Explain(ctx context.Context, input any, opts ...EvalOption) (Decision, *Trace, error) {
	tr := &tracer{}
	d, err := p.run(ctx, input, opts, tr)
	return d, &tr.out, err
}

// Text renders the trace for people. Line breaks, control characters and
// invisible characters in names and values are written as escapes such as \n
// or \u202e, so a value cannot change what the other lines show.
func (t *Trace) Text() string {
	var b strings.Builder
	// Everything that is not a constant of this function goes through esc.
	esc := func(v any) string { return printable.Text(fmt.Sprint(v)) }
	fmt.Fprintf(&b, "effect: %s\n", t.Effect)
	if t.Error != "" {
		fmt.Fprintf(&b, "error: %s\n", esc(t.Error))
	}
	for _, c := range t.Conflicts {
		fmt.Fprintf(&b, "conflict: %s\n", esc(c))
	}
	for _, l := range t.Layers {
		fmt.Fprintf(&b, "layer %s (%s): %s\n", esc(l.Name), esc(l.Mode), esc(l.Outcome))
		for _, p := range l.Policies {
			fmt.Fprintf(&b, "  policy %s: %s", esc(p.ID), esc(p.Outcome))
			if p.Disabled {
				b.WriteString(" (disabled)")
			}
			if p.DefaultUsed {
				b.WriteString(" (default)")
			}
			b.WriteByte('\n')
			for _, r := range p.Rules {
				id := r.ID
				if id == "" {
					id = "(default)"
				}
				fmt.Fprintf(&b, "    %s: %s", esc(id), esc(r.State))
				if r.Skip != "" {
					fmt.Fprintf(&b, " (%s)", esc(r.Skip))
				}
				if r.Error != "" {
					fmt.Fprintf(&b, ": %s", esc(r.Error))
				}
				b.WriteByte('\n')
				for _, a := range r.Attributes {
					if a.Missing {
						fmt.Fprintf(&b, "      %s is missing\n", esc(a.Path))
					} else {
						fmt.Fprintf(&b, "      %s = %s\n", esc(a.Path), esc(a.Value))
					}
				}
			}
		}
	}
	return b.String()
}

// tracer records an evaluation. Every method accepts a nil receiver.
type tracer struct {
	out    Trace
	input  map[string]any
	params map[string]any
	schema *Schema
	now    time.Time
	clock  func() time.Time
}

func (t *tracer) lastPolicy() *PolicyTrace {
	l := &t.out.Layers[len(t.out.Layers)-1]
	return &l.Policies[len(l.Policies)-1]
}

func (t *tracer) layer(name string, mode Mode) {
	if t != nil {
		t.out.Layers = append(t.out.Layers, LayerTrace{Name: name, Mode: mode})
	}
}

func (t *tracer) layerOutcome(o outcome) {
	if t != nil {
		t.out.Layers[len(t.out.Layers)-1].Outcome = o.String()
	}
}

func (t *tracer) policy(p *compiledPolicy) {
	if t != nil {
		t.params = p.params
		l := &t.out.Layers[len(t.out.Layers)-1]
		l.Policies = append(l.Policies, PolicyTrace{ID: p.id, Strategy: p.strategy, Disabled: p.disabled})
	}
}

func (t *tracer) beforeDefault(o outcome) {
	if t != nil {
		t.lastPolicy().Matched = o.String()
	}
}

func (t *tracer) policyDone(o outcome) {
	if t != nil {
		t.lastPolicy().Outcome = o.String()
	}
}

func (t *tracer) skip(r *compiledRule, why string) {
	if t != nil {
		p := t.lastPolicy()
		p.Rules = append(p.Rules, RuleTrace{ID: r.id, State: StateSkipped, Skip: why, Effect: r.effect, Type: r.typ})
	}
}

func (t *tracer) skipAll(rules []*compiledRule, why string) {
	for _, r := range rules {
		t.skip(r, why)
	}
}

func (t *tracer) conflict(text string) {
	if t != nil {
		t.out.Conflicts = append(t.out.Conflicts, text)
	}
}

// start records a rule and returns the function that records how it ended.
func (t *tracer) start(r *compiledRule) func(bool, *EvalError) {
	if t == nil {
		return func(bool, *EvalError) {}
	}
	begin := t.clock()
	return func(matched bool, failure *EvalError) {
		rt := RuleTrace{ID: r.id, State: StateNotMatched, Effect: r.effect, Type: r.typ, Nanos: t.clock().Sub(begin).Nanoseconds()}
		switch {
		case failure != nil:
			rt.State, rt.Error = StateFailed, failure.Reason
		case matched:
			rt.State = StateMatched
		}
		seen := map[string]bool{}
		for _, read := range r.reads {
			a := t.attribute(read)
			if !seen[a.Path] {
				seen[a.Path] = true
				rt.Attributes = append(rt.Attributes, a)
			}
		}
		p := t.lastPolicy()
		if r.id == "" {
			p.DefaultUsed = true
		}
		p.Rules = append(p.Rules, rt)
	}
}

func (t *tracer) attribute(read []string) Attribute {
	a := Attribute{Path: strings.Join(read, ".")}
	var (
		value  any
		schema *Schema
		ok     bool
	)
	switch read[0] {
	case "now":
		a.Value = t.now
		return a
	case "params":
		value, ok = t.params, true
	default:
		value, ok = t.input[read[0]]
		schema = t.schema.member(read[0])
	}
	if schema != nil && schema.Sensitive {
		a.Value = Redacted
		return a
	}
	for _, name := range read[1:] {
		m, isMap := value.(map[string]any)
		schema = schema.member(name)
		if schema != nil && schema.Sensitive {
			a.Value = Redacted
			return a
		}
		if !isMap {
			ok = false
			break
		}
		value, ok = m[name]
		if !ok {
			break
		}
	}
	if !ok {
		a.Missing = true
		return a
	}
	a.Value = redact(value, schema)
	return a
}

// member is the schema of a member of an object, or nil if unknown.
func (s *Schema) member(name string) *Schema {
	if s == nil {
		return nil
	}
	if f, ok := s.Fields[name]; ok {
		return f
	}
	return s.Items
}

// redact copies a value without the parts the schema marks sensitive.
func redact(v any, s *Schema) any {
	if s != nil && s.Sensitive {
		return Redacted
	}
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = redact(item, s.member(k))
		}
		return out
	case []any:
		var items *Schema
		if s != nil {
			items = s.Items
		}
		out := slices.Clone(x)
		for i := range out {
			out[i] = redact(out[i], items)
		}
		return out
	default:
		return v
	}
}

func (t *tracer) finish(revision string, d Decision, err error, took time.Duration) {
	t.out.Revision, t.out.Effect, t.out.Nanos = revision, d.Effect, took.Nanoseconds()
	if err != nil {
		t.out.Error = err.Error()
	}
}
