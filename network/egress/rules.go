package egress

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"

	policy "github.com/aurimasniekis/go-x/policy/core"
)

const (
	emergencyLayer = "emergency"
	// synthetic names the layer that stands in for the grants when only the
	// guard layers are asked.
	synthetic = "egress.synthetic-allow"
)

// Rules is a compiled rule set: what a [Source] serves. Make it with [Compile]
// or [CompileEmergency]; the zero Rules is refused. It is immutable and safe
// for concurrent use.
type Rules struct {
	full      *policy.Program // every layer
	guards    *policy.Program // the guard layers, and a grant of everything
	revision  string
	emergency bool
	rules     map[ruleKey]ruleInfo
	grants    []*policy.Program // each enabled grant policy on its own
	warnings  []string
}

type ruleKey struct{ layer, policy, rule string } // rule "" is the default

type ruleInfo struct {
	mode   policy.Mode
	effect policy.Effect
	// needsContent: the rule has an obligation that a tunnel cannot carry
	// out, which is every one but a demand for passthrough.
	needsContent bool
	// needs are the obligations, and the effect require_approval, that neither
	// a tunnel nor a lookup can carry out.
	needs []string
	// later holds the conditions that stand behind the first one reading
	// request, as a rule of its own, for [Blocker.RuleOrder]; nil if there are
	// none.
	later *policy.Program
}

// Revision returns the digest of the set.
func (r *Rules) Revision() string { return r.revision }

// Warnings returns what compiled but is probably not meant: a rule that carries
// both [ObligationWebSocket] and [ObligationBodyLimit], so that it never allows
// an upgrade, and a rule that names the action [ActionConnect] and asks for an
// approval, a credential, a limit, a header transform or a WebSocket. Of what a rule says on that action about a connection
// that is inspected, only a deny and [ObligationAudit] count; the others work
// on [ActionRequest].
//
// Only a comparison of action with ActionConnect by == or in is recognized: a
// rule that reaches the action another way is not named. The two obligations
// are named only when one rule carries both.
func (r *Rules) Warnings() []string { return slices.Clone(r.warnings) }

// Compile checks set against the schema of [Input] and returns the rules of a
// gateway. The obligation types of this package and the standard functions
// (hostMatches, glob, cidrContains, semverCompare) are registered; opts are
// further options of the engine.
//
// A rule may use only the obligation types of this package, with parameters it
// can carry out: a type that opts register does not compile. Those types cannot
// be advice, which nothing carries out. A literal compared with
// destination.host has to be in the form the host is given in: lower case, no
// trailing dot, no port. See [Rules.Warnings] too.
//
// A header transform or a response limit that could never be carried out does
// not compile: one in a rule that also asks for a tunnel or names
// [ActionConnect] without [ActionRequest], and a response limit beside
// [ObligationWebSocket] or in a rule whose condition requires
// request.websocket. Rules of which only the combination cannot be carried out
// compile, and the operation is refused when it is decided.
//
// Errors wrap [ErrInvalidRules] and, from the engine, policy.ErrInvalidPolicy
// or policy.ErrInvalidOption.
func Compile(ctx context.Context, set policy.Set, opts ...policy.Option) (*Rules, error) {
	return compile(ctx, set, false, opts)
}

// CompileEmergency compiles the emergency document: policies that only
// restrict, in one guard layer above all others. A document without policies
// is valid and restricts nothing; it has to exist, because a [Decider] refuses
// everything without it. Errors are those of [Compile].
func CompileEmergency(ctx context.Context, policies []policy.Policy, opts ...policy.Option) (*Rules, error) {
	set := policy.Set{Layers: []policy.Layer{{Name: emergencyLayer, Mode: policy.Guard, Policies: policies}}}
	return compile(ctx, set, true, opts)
}

func compile(ctx context.Context, set policy.Set, emergency bool, opts []policy.Option) (*Rules, error) {
	engine, err := policy.New(slices.Concat(ObligationTypes(), []policy.Option{policy.WithStandardFunctions()}, opts)...)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRules, err)
	}
	schema, err := Schema()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRules, err)
	}
	full, err := engine.Compile(ctx, set, schema)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRules, err)
	}
	guards := policy.Set{}
	for _, l := range set.Layers {
		if l.Mode == policy.Guard {
			guards.Layers = append(guards.Layers, l)
		}
	}
	guards.Layers = append(guards.Layers, policy.Layer{Name: synthetic, Mode: policy.Grant, Policies: []policy.Policy{{
		ID:    synthetic,
		Rules: []policy.Rule{{ID: "allow", Result: policy.RuleResult{Effect: policy.EffectAllow}}},
	}}})
	guarded, err := engine.Compile(ctx, guards, schema)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidRules, err)
	}
	r := &Rules{
		full: full, guards: guarded, revision: full.Revision(), emergency: emergency,
		rules: map[ruleKey]ruleInfo{{synthetic, synthetic, "allow"}: {mode: policy.Grant, effect: policy.EffectAllow}},
	}
	for _, l := range set.Layers {
		for i := range l.Policies {
			if err := r.index(l, &l.Policies[i]); err != nil {
				return nil, err
			}
			r.indexOrder(ctx, engine, schema, l.Name, &l.Policies[i])
			if l.Mode != policy.Grant || l.Policies[i].Disabled {
				continue
			}
			alone, err := engine.Compile(ctx, policy.Set{Layers: []policy.Layer{{
				Name: l.Name, Mode: policy.Grant, Policies: l.Policies[i : i+1],
			}}}, schema)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrInvalidRules, err)
			}
			r.grants = append(r.grants, alone)
		}
	}
	return r, nil
}

// index checks what the engine does not and keeps what the passthrough check
// needs to know about each rule.
func (r *Rules) index(l policy.Layer, p *policy.Policy) error {
	add := func(id, when string, result policy.RuleResult) error {
		fail := func(err error) error {
			return fmt.Errorf("%w: layer %q, policy %q, rule %q: %w", ErrInvalidRules, l.Name, p.ID, id, err)
		}
		if err := checkExpression(when); err != nil {
			return fail(err)
		}
		for _, x := range result.Compute {
			if err := checkExpression(x); err != nil {
				return fail(err)
			}
		}
		info := ruleInfo{mode: l.Mode, effect: result.Effect}
		for _, o := range result.Advice {
			if ownType(o.Type) {
				return fail(fmt.Errorf("%w: %s", errAdvice, o.Type))
			}
		}
		var dropped []string
		if result.Effect == policy.EffectRequireApproval {
			dropped = append(dropped, "require_approval")
			info.needs = append(info.needs, "require_approval")
		}
		socket, limited := false, false
		var headers terms // of the whole rule, so that it cannot contradict itself
		var inspected []string
		tunneled := false
		for _, o := range result.Obligations {
			var t terms
			if err := t.add(o); err != nil {
				return fail(err)
			}
			tunneled = tunneled || t.demand == demandPassthrough
			switch o.Type {
			case ObligationRequestHeaders, ObligationResponseHeaders, ObligationResponseLimit:
				if err := headers.add(o); err != nil {
					return fail(err)
				}
				inspected = append(inspected, o.Type)
				dropped = append(dropped, o.Type)
			}
			info.needsContent = info.needsContent || o.Type != ObligationTLS || t.demand != demandPassthrough
			switch o.Type {
			case ObligationApproval, ObligationCredential, ObligationBodyLimit, ObligationResponseLimit,
				ObligationRequestHeaders, ObligationResponseHeaders:
				if !slices.Contains(info.needs, o.Type) {
					info.needs = append(info.needs, o.Type)
				}
			}
			switch o.Type {
			case ObligationApproval, ObligationCredential:
				dropped = append(dropped, o.Type)
			case ObligationBodyLimit:
				dropped, limited = append(dropped, o.Type), true
			case ObligationWebSocket:
				if l.Mode != policy.Grant {
					return fail(fmt.Errorf("%w: %s", errPermission, o.Type))
				}
				socket = true
			}
		}
		if err := carriedOut(inspected, when, tunneled, socket, headers.maxResponse != nil); err != nil {
			return fail(err)
		}
		if socket && limited {
			r.warnings = append(r.warnings, fmt.Sprintf("layer %q, policy %q, rule %q: %s never allows an upgrade beside %s",
				l.Name, p.ID, id, ObligationWebSocket, ObligationBodyLimit))
		}
		if (len(dropped) > 0 || socket) && namesConnect(when) {
			warn := func(what string) {
				r.warnings = append(r.warnings, fmt.Sprintf("layer %q, policy %q, rule %q: on %s %s",
					l.Name, p.ID, id, ActionConnect, what))
			}
			if len(dropped) > 0 {
				warn(strings.Join(dropped, ", ") + " has no effect on an inspected connection (and refuses a tunnel)")
			}
			if socket {
				warn(ObligationWebSocket + " has no effect")
			}
		}
		r.rules[ruleKey{l.Name, p.ID, id}] = info
		return nil
	}
	for i := range p.Rules {
		rule := &p.Rules[i]
		if err := add(rule.ID, rule.When, rule.Result); err != nil {
			return err
		}
	}
	if p.Default != nil {
		return add("", "", *p.Default)
	}
	return nil
}

// indexOrder compiles, for the rules of p that read request before another
// condition, those later conditions alone. It serves explanations only, so what
// does not compile on its own is left out.
func (r *Rules) indexOrder(ctx context.Context, engine *policy.Engine, schema *policy.Schema, layer string, p *policy.Policy) {
	for i := range p.Rules {
		rule := &p.Rules[i]
		later := laterConditions(rule.When)
		if later == "" {
			continue
		}
		alone, err := engine.Compile(ctx, policy.Set{Layers: []policy.Layer{{
			Name: layer, Mode: policy.Grant, Policies: []policy.Policy{{
				ID: p.ID, Params: p.Params,
				Rules: []policy.Rule{{ID: rule.ID, When: later, Result: policy.RuleResult{Effect: policy.EffectAllow}}},
			}},
		}}}, schema)
		if err != nil {
			continue
		}
		key := ruleKey{layer, p.ID, rule.ID}
		info := r.rules[key]
		info.later = alone
		r.rules[key] = info
	}
}

// laterConditions returns the conditions of an && chain that do not read
// request and stand behind one that does, or "".
func laterConditions(source string) string {
	tree, err := parser.Parse(source)
	if err != nil {
		return ""
	}
	var later []string
	read := false
	var walk func(ast.Node)
	walk = func(n ast.Node) {
		if b, ok := n.(*ast.BinaryNode); ok && (b.Operator == "&&" || b.Operator == "and") {
			walk(b.Left)
			walk(b.Right)
			return
		}
		switch {
		case readsRequest(n):
			read = true
		case read:
			later = append(later, "("+n.String()+")")
		}
	}
	walk(tree.Node)
	return strings.Join(later, " && ")
}

// carriedOut refuses a rule whose header transforms or response limit can
// never be carried out.
func carriedOut(inspected []string, when string, tunneled, socket, limited bool) error {
	if len(inspected) == 0 {
		return nil
	}
	var why string
	switch {
	case tunneled:
		why = "beside a demand for a tunnel"
	case namesConnect(when) && !namesAction(when, ActionRequest):
		why = "in a rule for " + ActionConnect
	case limited && socket:
		why = "beside " + ObligationWebSocket
	case limited && requiresWebSocket(when):
		why = "on a WebSocket"
	default:
		return nil
	}
	return fmt.Errorf("%w: %s cannot be carried out %s", errObligation, strings.Join(inspected, ", "), why)
}

var errAdvice = errors.New("cannot be advice: nothing would carry it out")

var errPermission = errors.New("permits something: only a grant layer may carry it")

var errHiddenRead = errors.New("?. and ?? must not be used on request: a rule has to fail when it cannot see the request")

func ownType(t string) bool {
	switch t {
	case ObligationApproval, ObligationCredential, ObligationBodyLimit, ObligationTLS, ObligationAudit, ObligationWebSocket,
		ObligationRequestHeaders, ObligationResponseHeaders, ObligationResponseLimit:
		return true
	}
	return false
}

// checkExpression refuses an expression that would read an absent request
// without failing, or compares the host with what it can never be.
func checkExpression(source string) error {
	if source == "" {
		return nil
	}
	tree, err := parser.Parse(source)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	var v hiddenReads
	ast.Walk(&tree.Node, &v)
	if v.found {
		return errHiddenRead
	}
	h := hostLiterals{}
	ast.Walk(&tree.Node, &h)
	return h.err
}

type hiddenReads struct{ found bool }

// Visit implements ast.Visitor.
func (v *hiddenReads) Visit(n *ast.Node) {
	switch x := (*n).(type) {
	case *ast.MemberNode:
		v.found = v.found || x.Optional && readsRequest(x.Node)
	case *ast.BinaryNode:
		v.found = v.found || x.Operator == "??" && readsRequest(x.Left)
	}
}

func readsRequest(n ast.Node) bool {
	var f requestFinder
	ast.Walk(&n, &f)
	return f.found
}

type requestFinder struct{ found bool }

// Visit implements ast.Visitor.
func (f *requestFinder) Visit(n *ast.Node) {
	if id, ok := (*n).(*ast.IdentifierNode); ok && id.Value == "request" {
		f.found = true
	}
}
