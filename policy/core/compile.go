package policy

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/policy/core/internal/document"
	"github.com/aurimasniekis/go-x/policy/core/internal/exprvm"
)

// Program is a compiled Set. It is immutable and safe for concurrent use. The
// zero Program is not usable.
type Program struct {
	engine   *Engine
	limits   Limits
	schema   *Schema
	revision string
	typed    bool
	layers   []compiledLayer
}

// Revision returns the digest of the compiled set, with parameter overrides
// applied. It does not cover the schema, the limits or registered functions.
func (p *Program) Revision() string { return p.revision }

type compiledLayer struct {
	name     string
	mode     Mode
	policies []*compiledPolicy
}

type compiledPolicy struct {
	id       string
	digest   string
	disabled bool
	strategy Strategy
	params   map[string]any
	rules    []*compiledRule // in evaluation order
	fallback *compiledRule   // the default, or nil
}

type compiledRule struct {
	id       string // "" for the default
	priority int
	disabled bool
	when     *exprvm.Program // nil always matches
	effect   Effect
	reason   string

	typ     string
	schema  *Schema // of the parameters of typ
	params  map[string]any
	compute []compiledCompute

	obligations []compiledObligation
	advice      []Obligation
	reads       [][]string
}

type compiledCompute struct {
	name string
	expr *exprvm.Program
}

type compiledObligation struct {
	Obligation
	key   string // canonical parameters
	merge Merge
}

type compileConfig struct {
	params map[string]map[string]any
}

// CompileOption changes one Compile call.
type CompileOption func(*compileConfig) error

// WithParams overrides parameters that the policy with this ID declares. An
// unknown policy or an undeclared parameter makes Compile fail.
func WithParams(policyID string, params map[string]any) CompileOption {
	return func(c *compileConfig) error {
		if c.params[policyID] == nil {
			c.params[policyID] = map[string]any{}
		}
		maps.Copy(c.params[policyID], params)
		return nil
	}
}

type compiler struct {
	engine   *Engine
	program  *Program
	env      exprvm.Env
	steps    int64
	bytes    int
	typed    *bool
	override map[string]map[string]any
	errs     []*CompileError
	stop     bool // further errors would only repeat the last one
	index    int  // of the policy being compiled among those of the set
}

// report keeps e, found at the JSON Pointer path.
func (c *compiler) report(e CompileError, path, digest string) {
	// A context that ended is the error of the call if there is no other, and
	// is never one of the problems.
	if ended(e.Err) {
		c.stop = true
		if len(c.errs) > 0 {
			return
		}
	}
	if len(c.errs) >= MaxProblems {
		return
	}
	e.info = &compileInfo{path: path, digest: digest, index: c.index}
	c.errs = append(c.errs, &e)
	c.stop = c.stop || len(c.errs) >= MaxProblems
}

// failed returns the first error with the others attached, or nil.
func (c *compiler) failed(set Set) error {
	if len(c.errs) == 0 {
		return nil
	}
	c.count(set)
	c.errs[0].info.rest = c.errs[1:]
	return c.errs[0]
}

// count says of each error which of the equal policies of the set it is about,
// so that [Problems] can tell their sources apart. Only a refused set pays.
func (c *compiler) count(set Set) {
	if !slices.ContainsFunc(c.errs, func(e *CompileError) bool { return e.info.digest != "" }) {
		return
	}
	total := map[string]int{}
	nth := map[int]int{} // by the index of a policy
	index := 0
	for _, l := range set.Layers {
		for j := range l.Policies {
			d := digestOf(l.Policies[j])
			nth[index] = total[d]
			total[d]++
			index++
		}
	}
	for _, e := range c.errs {
		e.info.nth, e.info.of = nth[e.info.index], total[e.info.digest]
	}
}

// Compile checks every policy of the set against the schema, disabled ones
// included, and returns a program. Errors wrap ErrInvalidPolicy (a
// *CompileError), ErrInvalidSchema, ErrInvalidOption or the context's error.
// It goes on after a policy error as far as that is safe, so that [Problems]
// can list several.
func (e *Engine) Compile(ctx context.Context, set Set, schema *Schema, opts ...CompileOption) (*Program, error) {
	cfg := compileConfig{params: map[string]map[string]any{}}
	for _, opt := range opts {
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	limits, err := e.limits.withDefaults()
	if err != nil {
		return nil, err
	}
	root, err := schema.clone("schema", 0)
	if err != nil {
		return nil, err
	}
	if err := e.root(root); err != nil {
		return nil, err
	}
	longest := limits.MaxString
	rootType := exprType(root, &longest)

	c := &compiler{
		engine:  e,
		program: &Program{engine: e, limits: limits, schema: root},
		env: exprvm.Env{
			Root:  rootType,
			Funcs: e.funcs,
			Limits: exprvm.Limits{
				Compare: limits.MaxSteps, Input: limits.MaxInputBytes,
				Bytes: limits.MaxExpressionBytes, Nodes: limits.MaxExpressionNodes,
				Depth: limits.MaxDepth, Items: limits.MaxItems, String: longest,
			},
		},
		override: cfg.params,
	}
	effective, err := c.set(ctx, set)
	if err == nil {
		err = c.failed(set)
	}
	if err != nil {
		return nil, err
	}
	for id := range c.override {
		return nil, fmt.Errorf("%w: parameters for unknown policy %q", ErrInvalidOption, id)
	}
	c.program.typed = c.typed != nil && *c.typed
	if c.program.typed && len(c.program.layers) != 1 {
		c.report(CompileError{Err: problem("a set with typed results has exactly one layer")}, "/layers", "")
		return nil, c.failed(set)
	}
	c.program.revision, err = effective.Digest()
	if err != nil {
		return nil, err
	}
	return c.program, nil
}

// root checks that s can describe an input of this engine.
func (e *Engine) root(s *Schema) error {
	if s.Type != TypeObject {
		return fmt.Errorf("%w: the input must be an object", ErrInvalidSchema)
	}
	for name := range s.Fields {
		if _, clash := e.funcs[name]; clash || !usableName(name) {
			return fmt.Errorf("%w: %q is reserved and cannot name an input field", ErrInvalidSchema, name)
		}
	}
	return nil
}

func exprType(s *Schema, longest *int) *exprvm.Type {
	if s == nil {
		return nil
	}
	*longest = max(*longest, s.MaxLength)
	kinds := map[Type]exprvm.Kind{
		TypeAny: exprvm.Any, TypeObject: exprvm.Object, TypeList: exprvm.List, TypeString: exprvm.String,
		TypeInt: exprvm.Int, TypeFloat: exprvm.Float, TypeBool: exprvm.Bool, TypeTime: exprvm.Time,
	}
	t := &exprvm.Type{Kind: kinds[s.Type], Open: s.Open, Elem: exprType(s.Items, longest), MaxItems: s.MaxItems}
	if s.Type == TypeObject {
		t.Fields = make(map[string]*exprvm.Field, len(s.Fields))
		for name, f := range s.Fields {
			t.Fields[name] = &exprvm.Field{Type: exprType(f, longest), Required: f.Required}
		}
	}
	return t
}

func (c *compiler) set(ctx context.Context, set Set) (Set, error) {
	effective := Set{Layers: make([]Layer, len(set.Layers))}
	total := len(set.Layers)
	c.program.layers = make([]compiledLayer, 0, total)
	layers := map[string]bool{}
	policies := map[string]bool{}
	next := 0 // the index of the policy that follows
	for i, l := range set.Layers {
		if c.stop {
			break
		}
		at := pointerIndex("/layers", i)
		fail := func(member, msg string) {
			c.report(CompileError{Layer: l.Name, Err: detail(msg)}, at+member, "")
		}
		switch {
		case !typeName.MatchString(l.Name):
			fail("/name", "invalid layer name")
		case layers[l.Name]:
			fail("/name", "duplicate layer name")
		case l.Mode != Guard && l.Mode != Grant:
			fail("/mode", "mode must be guard or grant")
		}
		layers[l.Name] = true
		out := compiledLayer{name: l.Name, mode: l.Mode}
		effective.Layers[i] = Layer{Name: l.Name, Mode: l.Mode}
		for j := range l.Policies {
			if c.stop {
				return effective, nil
			}
			p := l.Policies[j]
			if err := ctx.Err(); err != nil {
				if len(c.errs) > 0 {
					return effective, nil
				}
				return Set{}, fmt.Errorf("policy: %w", err)
			}
			c.index = next
			next++
			switch {
			case !typeName.MatchString(p.ID):
				c.report(CompileError{Layer: l.Name, Policy: p.ID, Err: problem("invalid policy id")}, "/id", digestOf(p))
			case policies[p.ID]:
				c.report(CompileError{Layer: l.Name, Policy: p.ID, Err: problem("duplicate policy id")}, "/id", digestOf(p))
			}
			policies[p.ID] = true
			cp, used := c.policy(ctx, l.Name, p)
			out.policies = append(out.policies, cp)
			effective.Layers[i].Policies = append(effective.Layers[i].Policies, used)
		}
		c.program.layers = append(c.program.layers, out)
	}
	return effective, nil
}

// digestOf is the digest of a policy, or "" for one without a canonical form.
func digestOf(p Policy) string {
	d, err := p.Digest()
	if err != nil {
		return ""
	}
	return d
}

// normalize makes literal values independent of the form they were written
// in: integral numbers become int.
func normalize(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, problem("null is not a value")
	case float64:
		if x != math.Trunc(x) {
			return x, nil
		}
		if math.Abs(x) >= maxExact {
			return nil, problem("integer is too large to be exact")
		}
		return int(x), nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			y, err := normalize(item)
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			y, err := normalize(item)
			if err != nil {
				return nil, err
			}
			out[k] = y
		}
		return out, nil
	default:
		return x, nil
	}
}

// normalizeMap is normalize for parameters; an empty map becomes nil.
func normalizeMap(m map[string]any) (out map[string]any, err error) {
	if len(m) == 0 {
		return out, nil
	}
	v, err := normalize(m)
	if err != nil {
		return out, err
	}
	out, _ = v.(map[string]any)
	return out, nil
}

// copyPolicy returns a private copy of p, so that Go-built policies behave
// exactly like decoded ones and later changes by the caller have no effect.
func copyPolicy(p Policy) (Policy, int, error) {
	b, err := p.Canonical()
	if err != nil {
		return Policy{}, 0, err
	}
	var out Policy
	if err := json.Unmarshal(b, &out); err != nil {
		return Policy{}, 0, fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}
	return out, len(b), nil
}

func paramType(v any) *exprvm.Type {
	switch x := v.(type) {
	case string:
		return &exprvm.Type{Kind: exprvm.String}
	case int:
		return &exprvm.Type{Kind: exprvm.Int}
	case float64:
		return &exprvm.Type{Kind: exprvm.Float}
	case bool:
		return &exprvm.Type{Kind: exprvm.Bool}
	case []any:
		var elem *exprvm.Type
		for i, item := range x {
			t := paramType(item)
			if i == 0 {
				elem = t
			} else if !reflect.DeepEqual(t, elem) {
				return &exprvm.Type{Kind: exprvm.List}
			}
		}
		return &exprvm.Type{Kind: exprvm.List, Elem: elem}
	case map[string]any:
		t := &exprvm.Type{Kind: exprvm.Object, Fields: map[string]*exprvm.Field{}}
		for name, item := range x {
			t.Fields[name] = &exprvm.Field{Type: paramType(item), Required: true}
		}
		return t
	default:
		return nil
	}
}

// policy compiles one policy. After an error it returns what it has, which is
// never used.
func (c *compiler) policy(ctx context.Context, layer string, source Policy) (*compiledPolicy, Policy) {
	digested := ""
	fail := func(rule, field, path string, err error) {
		if digested == "" {
			digested = digestOf(source)
		}
		c.report(CompileError{Layer: layer, Policy: source.ID, Rule: rule, Field: field, Err: err}, path, digested)
	}
	failf := func(rule, path, format string, args ...any) {
		fail(rule, "", path, problem(format, args...))
	}
	p, size, err := copyPolicy(source)
	if err != nil {
		fail("", "", "", err)
		return nil, Policy{}
	}
	c.bytes += size
	limits := c.program.limits
	switch {
	case c.bytes > limits.MaxSetBytes:
		failf("", "", "the set is over %d bytes", limits.MaxSetBytes)
		c.stop = true
		return nil, p
	case p.APIVersion != APIVersion:
		failf("", "/apiVersion", "unknown apiVersion %q", p.APIVersion)
		return nil, p
	case len(p.Rules) > limits.MaxRules:
		failf("", "/rules", "more than %d rules", limits.MaxRules)
		return nil, p
	}
	switch p.Strategy {
	case DenyOverrides, AllowOverrides, FirstApplicable, HighestPriority, CollectAll:
	default:
		failf("", "/strategy", "unknown strategy %q", p.Strategy)
		return nil, p
	}

	params, err := c.params(&p)
	if err != nil {
		fail("", "params", "/params", err)
		return nil, p
	}
	env := c.env
	env.Params = paramType(params)

	digest, err := p.Digest()
	if err != nil {
		fail("", "", "", err)
		return nil, p
	}
	cp := &compiledPolicy{id: p.ID, digest: digest, disabled: p.Disabled, strategy: p.Strategy, params: params}
	kind := func(typed bool) error {
		if c.typed == nil {
			c.typed = &typed
		}
		if *c.typed != typed {
			return problem("effects and typed results cannot be mixed")
		}
		return nil
	}
	before := len(c.errs)
	ids := map[string]bool{}
	for i := range p.Rules {
		if c.stop {
			return cp, p
		}
		r := &p.Rules[i]
		at := pointerIndex("/rules", i)
		switch {
		case !typeName.MatchString(r.ID):
			failf(r.ID, at+"/id", "invalid rule id")
		case ids[r.ID]:
			failf(r.ID, at+"/id", "duplicate rule id")
		case r.Priority != 0 && p.Strategy != HighestPriority:
			failf(r.ID, at+"/priority", "priority needs the highest_priority strategy")
		}
		ids[r.ID] = true
		cr := &compiledRule{id: r.ID, priority: r.Priority, disabled: r.Disabled}
		if r.When != "" {
			prog, err := c.expression(ctx, env, r.When, exprvm.BoolResult)
			if err != nil {
				fail(r.ID, "when", at+"/when", err)
			} else {
				cr.when, cr.reads = prog, prog.Reads
			}
		}
		ok := c.result(ctx, env, cr, r.Result, func(field, path string, err error) {
			fail(r.ID, field, at+"/result"+path, err)
		})
		if ok {
			if err := kind(cr.typ != ""); err != nil {
				fail(r.ID, "", at+"/result", err)
			}
		}
		cp.rules = append(cp.rules, cr)
	}
	if p.Default != nil && !c.stop {
		cr := &compiledRule{}
		ok := c.result(ctx, env, cr, *p.Default, func(field, path string, err error) {
			fail("", "default "+field, "/default"+path, err)
		})
		if ok {
			if err := kind(cr.typ != ""); err != nil {
				fail("", "default ", "/default", err)
			}
		}
		cp.fallback = cr
	}
	if len(c.errs) == before && c.typed != nil && (len(cp.rules) > 0 || cp.fallback != nil) {
		typed := *c.typed
		switch {
		case typed && (p.Strategy == DenyOverrides || p.Strategy == AllowOverrides):
			failf("", "/strategy", "typed results need first_applicable, highest_priority or collect_all")
		case !typed && p.Strategy == CollectAll:
			failf("", "/strategy", "collect_all is for typed results")
		}
	}
	if p.Strategy == HighestPriority {
		slices.SortStableFunc(cp.rules, func(a, b *compiledRule) int {
			switch {
			case a.priority > b.priority:
				return -1
			case a.priority < b.priority:
				return 1
			}
			return 0
		})
	}
	return cp, p
}

// params applies the overrides to the parameters of p and checks them.
func (c *compiler) params(p *Policy) (map[string]any, error) {
	params, err := normalizeMap(p.Params)
	if err != nil {
		return nil, err
	}
	if over, ok := c.override[p.ID]; ok {
		delete(c.override, p.ID)
		b, err := canonicalJSON(over)
		var values map[string]any
		if err == nil {
			err = json.Unmarshal(b, &values)
		}
		if err == nil {
			values, err = normalizeMap(values)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidOption, err)
		}
		for name, v := range values {
			if _, ok := params[name]; !ok {
				return nil, fmt.Errorf("%w: parameter %q is not declared", ErrInvalidOption, name)
			}
			params[name] = v
		}
	}
	p.Params = params
	if params == nil {
		params = map[string]any{}
	}
	// Expressions loop over and scan parameters like input, so the same
	// limits apply to them.
	conv := converter{limits: c.program.limits}
	if _, err := conv.value(reflect.ValueOf(params), anySchema(), &valuePath{name: "params"}, 0); err != nil {
		return nil, detail(err.Error())
	}
	return params, nil
}

func (c *compiler) expression(ctx context.Context, env exprvm.Env, source string, want exprvm.Result) (*exprvm.Program, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("policy: %w", err)
	}
	prog, err := exprvm.Compile(source, env, want)
	if err != nil {
		return nil, err
	}
	c.steps = min(c.steps+prog.Cost, math.MaxInt64/2)
	if c.steps > int64(c.program.limits.MaxSteps) {
		c.stop = true
		return nil, problem("the set's expressions up to this one cost %d steps, over Limits.MaxSteps (%d): "+
			"bound the lists they loop over (Schema.MaxItems or Limits.MaxItems), or raise Limits.MaxSteps",
			c.steps, c.program.limits.MaxSteps)
	}
	return prog, nil
}

// literal checks parameters against the schema of their type and returns them
// converted. Fields that will be computed are not required yet.
func (c *compiler) literal(params map[string]any, s *Schema, computed map[string]string) (out map[string]any, err error) {
	if len(computed) > 0 {
		relaxed := *s
		relaxed.Fields = maps.Clone(s.Fields)
		for name := range computed {
			if f := relaxed.Fields[name]; f != nil {
				optional := *f
				optional.Required = false
				relaxed.Fields[name] = &optional
			}
		}
		s = &relaxed
	}
	params, err = normalizeMap(params)
	if err != nil {
		return out, err
	}
	conv := converter{limits: c.program.limits}
	v, err := conv.value(reflect.ValueOf(params), s, &valuePath{name: "parameters"}, 0)
	if err != nil {
		// The text names paths only; it is not an input error.
		return out, detail(err.Error())
	}
	if m, _ := v.(map[string]any); len(m) > 0 {
		out = m
	}
	return out, nil
}

func (c *compiler) obligation(o Obligation) (compiledObligation, error) {
	t, ok := c.engine.obligations[o.Type]
	if !ok {
		return compiledObligation{}, problem("obligation type %q is not registered", o.Type)
	}
	params, err := c.literal(o.Parameters, t.schema, nil)
	if err != nil {
		return compiledObligation{}, fmt.Errorf("obligation %q: %w", o.Type, err)
	}
	key, err := canonicalJSON(params)
	if err != nil {
		return compiledObligation{}, err
	}
	return compiledObligation{Type: o.Type, Parameters: params, key: string(key), merge: t.merge}, nil
}

// result fills cr from r. It reports each error with the field and the path
// below the result, and returns whether there was none.
func (c *compiler) result(
	ctx context.Context, env exprvm.Env, cr *compiledRule, r RuleResult,
	report func(field, path string, err error),
) bool {
	cr.effect, cr.reason, cr.typ = r.Effect, r.Reason, r.Type
	ok := true
	fail := func(field, path string, err error) bool {
		ok = false
		report(field, path, err)
		return false
	}
	whole := func(format string, args ...any) bool { return fail("result", "", problem(format, args...)) }
	switch {
	case r.Effect > EffectDeny:
		return fail("result", "/effect", problem("unknown effect"))
	case r.Effect != EffectNone:
		if r.Type != "" || len(r.Parameters) > 0 || len(r.Compute) > 0 {
			return whole("a result with an effect cannot have type, parameters or compute")
		}
		if r.Effect == EffectDeny && (len(r.Obligations) > 0 || len(r.Advice) > 0) {
			return whole("a deny carries no obligations or advice")
		}
		for i, o := range r.Obligations {
			co, err := c.obligation(o)
			if err != nil {
				fail("obligations", pointerIndex("/obligations", i), err)
				continue
			}
			cr.obligations = append(cr.obligations, co)
		}
		for i, o := range r.Advice {
			co, err := c.obligation(o)
			if err != nil {
				fail("advice", pointerIndex("/advice", i), err)
				continue
			}
			cr.advice = append(cr.advice, co.Obligation)
		}
		return ok
	case r.Type == "":
		return whole("a result needs an effect or a type")
	case len(r.Obligations) > 0 || len(r.Advice) > 0:
		return whole("a typed result cannot have obligations or advice")
	}
	cr.schema = c.engine.results[r.Type]
	if cr.schema == nil {
		return fail("result", "/type", problem("result type %q is not registered", r.Type))
	}
	params, err := c.literal(r.Parameters, cr.schema, r.Compute)
	if err != nil {
		fail("parameters", "/parameters", err)
	}
	cr.params = params
	for _, name := range slices.Sorted(maps.Keys(r.Compute)) {
		field, path := "compute."+name, document.Pointer("/compute", name)
		if _, ok := r.Parameters[name]; ok {
			fail(field, path, problem("the parameter is also given literally"))
			continue
		}
		if cr.schema.Fields[name] == nil && !cr.schema.Open {
			fail(field, path, problem("type %q has no parameter %q", r.Type, name))
			continue
		}
		prog, err := c.expression(ctx, env, r.Compute[name], exprvm.AnyResult)
		if err != nil {
			fail(field, path, err)
			continue
		}
		cr.compute = append(cr.compute, compiledCompute{name: name, expr: prog})
		cr.reads = append(cr.reads, prog.Reads...)
	}
	return ok
}

// at is the time a program sees as now.
func (e *Engine) now() time.Time {
	if e.clock != nil {
		return e.clock()
	}
	return time.Now()
}
