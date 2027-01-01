package exprvm

import (
	"fmt"
	"regexp/syntax"
	"slices"
	"strings"
	"time"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/file"
)

type posError struct {
	loc file.Location
	msg string
}

func (e *posError) Error() string { return e.msg }

func errAt(n ast.Node, format string, args ...any) error {
	return &posError{loc: n.Location(), msg: fmt.Sprintf(format, args...)}
}

// value is what the walker knows about the result of a node.
type value struct {
	typ   *Type
	size  int      // upper bound of the length in bytes, if a string
	path  []string // set while the node is a plain attribute path
	empty bool     // the literal [], or only ever that
}

type scope struct {
	depth    int
	mult     int64 // how often the node can run
	elem     *Type // item of the innermost predicate
	elemSize int   // longest string an item of a literal list may be
	optional bool  // an absent top-level variable is accepted here
}

type walker struct {
	env   Env
	nodes int
	cost  int64
	reads map[string][]string
}

func (w *walker) use(v value) {
	if len(v.path) > 0 {
		w.reads[strings.Join(v.path, "\x00")] = v.path
	}
}

// paths returns the recorded reads without those that a longer one covers.
func (w *walker) paths() [][]string {
	for k := range w.reads {
		for other := range w.reads {
			if strings.HasPrefix(other, k+"\x00") {
				delete(w.reads, k)
				break
			}
		}
	}
	return sortedPaths(w.reads)
}

func (w *walker) charge(s scope, steps int64) {
	w.cost = min(maxCost, w.cost+mul(s.mult, steps))
}

// textSteps is the charge of an operation that scans size bytes, such as a
// regular expression or a case change: just under 2,000 for the default 4 KiB
// string, which leaves room for the nodes around it so that one such scan fits
// in a loop over a full list.
func textSteps(size int) int64 { return max(1, int64(size)*1000/2048-16) }

// compareSteps is the extra charge of comparing strings of size bytes, which
// costs far less per byte than a scan.
func compareSteps(size int) int64 { return int64(size) / 1024 }

// patternSteps charges a regular expression by text size times program size.
// Short text has its own floor: textSteps leaves almost nothing of it, and a
// large program is slow however short the text is.
func patternSteps(size, instructions int) int64 {
	return mul(max(textSteps(size), min((int64(size)+1)/2+4, shortTextSteps)), 1+int64(instructions)/patternUnit)
}

const (
	patternUnit = 16
	// shortTextSteps is the most the floor for short text adds up to.
	shortTextSteps = 200
	// MaxPatternInstructions bounds the compiled size of a matches pattern.
	MaxPatternInstructions = 1000
)

func instructions(pattern string) (int, error) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return 0, fmt.Errorf("%w", err)
	}
	prog, err := syntax.Compile(re.Simplify())
	if err != nil {
		return 0, fmt.Errorf("%w", err)
	}
	return len(prog.Inst), nil
}

// internal builds a call of one of the walker's own functions.
func internal(name string, at ast.Node, args ...ast.Node) ast.Node {
	callee := &ast.IdentifierNode{Value: name}
	call := &ast.CallNode{Callee: callee, Arguments: args}
	for _, n := range append([]ast.Node{callee, call}, args...) {
		if n.Location() == (file.Location{}) {
			n.SetLocation(at.Location())
		}
	}
	return call
}

// need makes an operand that may be nil fail instead.
func need(n ast.Node, v value) ast.Node {
	switch n.(type) {
	case *ast.StringNode, *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode, *ast.ArrayNode:
		return n
	}
	return internal(presentName, n, n, &ast.StringNode{Value: strings.Join(v.path, ".")})
}

// overflows reports kinds whose arithmetic is on integers, or may be.
func overflows(k ...Kind) bool {
	return slices.ContainsFunc(k, func(k Kind) bool { return k == Int || k == duration || k == Any })
}

// measured makes the run count what an argument holds, if it may hold more
// than its length says.
func measured(n ast.Node, v value) ast.Node {
	k := v.typ.kind()
	if !deep(k) || k == List && v.typ.Elem != nil && !deep(v.typ.Elem.Kind) {
		return n
	}
	return internal(measureName, n, &ast.IdentifierNode{Value: meterName}, n)
}

// items is the longest the list v can be.
func (w *walker) items(v value) int64 {
	if v.typ.kind() == List && v.typ.MaxItems > 0 {
		return int64(min(v.typ.MaxItems, w.env.Limits.Items))
	}
	return int64(w.env.Limits.Items)
}

func isNil(n ast.Node) bool {
	_, ok := n.(*ast.NilNode)
	return ok
}

// deep reports kinds whose comparison may walk a whole structure.
func deep(k Kind) bool { return k == Any || k == Object || k == List }

// child walks a node and records it as a read.
func (w *walker) child(n *ast.Node, s scope) (value, error) {
	v, err := w.walk(n, s)
	if err != nil {
		return value{}, err
	}
	w.use(v)
	return v, nil
}

func scalar(k Kind) value {
	return value{typ: &Type{Kind: k}}
}

func (w *walker) text(size int) value { return value{typ: &Type{Kind: String}, size: size} }

func (w *walker) typed(t *Type, path []string) value {
	v := value{typ: t, path: path}
	if k := t.kind(); k == String || k == Any {
		v.size = w.env.Limits.String
	}
	return v
}

// walk visits one node. Whatever made it, a value of unknown type may be as
// long as the longest string, or longer if its parts were.
func (w *walker) walk(n *ast.Node, s scope) (value, error) {
	v, err := w.visit(n, s)
	if _, isNil := (*n).(*ast.NilNode); !isNil && v.typ.kind() == Any {
		v.size = max(v.size, w.env.Limits.String)
	}
	return v, err
}

func (w *walker) visit(n *ast.Node, s scope) (value, error) {
	w.nodes++
	if w.nodes > w.env.Limits.Nodes {
		return value{}, errAt(*n, "expression has more than %d nodes", w.env.Limits.Nodes)
	}
	// Every node costs a step each time it can run.
	if _, wrapper := (*n).(*ast.PredicateNode); !wrapper {
		w.charge(s, 1)
	}
	optional := s.optional
	s.optional = false
	switch node := (*n).(type) {
	case *ast.NilNode:
		return value{}, nil
	case *ast.IntegerNode:
		return scalar(Int), nil
	case *ast.FloatNode:
		return scalar(Float), nil
	case *ast.BoolNode:
		return scalar(Bool), nil
	case *ast.StringNode:
		return w.text(len(node.Value)), nil
	case *ast.IdentifierNode:
		return w.identifier(n, node, optional)
	case *ast.UnaryNode:
		v, err := w.child(&node.Node, s)
		if err != nil {
			return value{}, err
		}
		if node.Operator == "-" || node.Operator == "+" {
			_, literal := node.Node.(*ast.IntegerNode)
			if node.Operator == "-" && !literal && overflows(v.typ.kind()) {
				ast.Patch(n, internal(negName, node, node.Node))
			}
			return value{typ: v.typ, size: v.size}, nil
		}
		return scalar(Bool), nil
	case *ast.BinaryNode:
		return w.binary(n, node, s)
	case *ast.ChainNode:
		s.optional = optional
		return w.walk(&node.Node, s)
	case *ast.MemberNode:
		return w.member(n, node, s)
	case *ast.CallNode:
		return w.call(node, s)
	case *ast.BuiltinNode:
		return w.builtin(n, node, s)
	case *ast.PredicateNode:
		v, err := w.child(&node.Node, s)
		return v, err
	case *ast.PointerNode:
		if node.Name != "" {
			return value{}, errAt(node, "#%s is not supported", node.Name)
		}
		v := w.typed(s.elem, nil)
		v.size = max(v.size, s.elemSize)
		return v, nil
	case *ast.ConditionalNode:
		// "a ?: b" holds one node twice, and a node is rewritten only once.
		if node.Cond == node.Exp1 {
			return value{}, errAt(node, "a ?: b is not supported; write the condition and both results, or use ??")
		}
		if _, err := w.child(&node.Cond, s); err != nil {
			return value{}, err
		}
		a, err := w.child(&node.Exp1, s)
		if err != nil {
			return value{}, err
		}
		b, err := w.child(&node.Exp2, s)
		if err != nil {
			return value{}, err
		}
		return either(a, b), nil
	case *ast.ArrayNode:
		// Loops over values of unknown type are charged by Items, so no
		// literal may be longer.
		if len(node.Nodes) > w.env.Limits.Items {
			return value{}, errAt(node, "a list literal has more than %d items", w.env.Limits.Items)
		}
		var elem value
		for i := range node.Nodes {
			v, err := w.child(&node.Nodes[i], s)
			if err != nil {
				return value{}, err
			}
			if i == 0 {
				elem = v
			} else {
				elem = either(elem, v)
			}
			// An absent element must not pass as one that matched nothing.
			if !isNil(node.Nodes[i]) {
				node.Nodes[i] = need(node.Nodes[i], v)
			}
		}
		return value{typ: &Type{Kind: List, Elem: elem.typ, MaxItems: len(node.Nodes)}, size: elem.size, empty: len(node.Nodes) == 0}, nil
	case *ast.SliceNode:
		return value{}, errAt(node, "slices are not supported")
	case *ast.MapNode, *ast.PairNode:
		return value{}, errAt(node, "map literals are not supported")
	case *ast.VariableDeclaratorNode:
		return value{}, errAt(node, "variables (let) are not supported")
	case *ast.SequenceNode:
		return value{}, errAt(node, "sequences (;) are not supported")
	default:
		return value{}, errAt(node, "this syntax is not supported")
	}
}

// either is the value of a node that yields a or b. Only a scalar type that
// both have is kept: an object, a list and their bounds say nothing about the
// other side.
func either(a, b value) value {
	out := value{size: max(a.size, b.size)}
	switch k := a.typ.kind(); {
	case k != b.typ.kind():
	case k == List:
		return eitherList(a, b)
	case k != Object:
		out.typ = a.typ
	}
	return out
}

// eitherList keeps a list that holds what either may: the larger bound, if
// both have one, and an item type only if both agree. The empty literal adds
// no items, so the other side says everything.
func eitherList(a, b value) value {
	size := max(a.size, b.size)
	switch {
	case a.empty:
		return value{typ: b.typ, size: size, empty: b.empty}
	case b.empty:
		return value{typ: a.typ, size: size}
	}
	t := &Type{Kind: List, Elem: either(value{typ: a.typ.Elem}, value{typ: b.typ.Elem}).typ}
	if a.typ.MaxItems > 0 && b.typ.MaxItems > 0 {
		t.MaxItems = max(a.typ.MaxItems, b.typ.MaxItems)
	}
	return value{typ: t, size: size}
}

func (w *walker) identifier(n *ast.Node, node *ast.IdentifierNode, optional bool) (value, error) {
	name := node.Value
	switch {
	case name == NowName:
		return value{typ: &Type{Kind: Time}, path: []string{name}}, nil
	case name == ParamsName:
		return value{typ: w.env.Params, path: []string{name}}, nil
	case name == "$env" || strings.HasPrefix(name, "__"):
		return value{}, errAt(node, "%s is not available", name)
	}
	var f *Field
	if w.env.Root != nil {
		f = w.env.Root.Fields[name]
	}
	var t *Type
	switch {
	case f != nil:
		t = f.Type
		if f.Required {
			return w.typed(t, []string{name}), nil
		}
	case w.env.Root == nil || !w.env.Root.Open:
		return value{}, errAt(node, "unknown name %s", name)
	default:
		t = w.env.Root.Elem
	}
	if !optional {
		ast.Patch(n, checked(&ast.IdentifierNode{Value: rootName}, &ast.StringNode{Value: name}, name, node))
	}
	return w.typed(t, []string{name}), nil
}

// unshare gives the second comparison of a chain such as "a < b < c" its own
// copy of b: the parser uses one node twice, and a node is rewritten only once.
func (w *walker) unshare(node *ast.BinaryNode) error {
	right, ok := node.Right.(*ast.BinaryNode)
	if !ok || node.Operator != "&&" {
		return nil
	}
	left, ok := node.Left.(*ast.BinaryNode)
	if ok && left.Operator == "&&" {
		left, ok = left.Right.(*ast.BinaryNode)
	}
	if !ok || left.Right != right.Left {
		return nil
	}
	budget := w.env.Limits.Nodes
	middle := clone(right.Left, &budget)
	if budget < 0 {
		return errAt(node, "expression has more than %d nodes", w.env.Limits.Nodes)
	}
	right.Left = middle
	return nil
}

// clone copies a tree of the nodes the walker accepts; others it refuses
// before rewriting anything. It stops once the budget is below zero.
func clone(n ast.Node, budget *int) ast.Node {
	*budget--
	if *budget < 0 {
		return n
	}
	one := func(n ast.Node) ast.Node { return clone(n, budget) }
	all := func(in []ast.Node) []ast.Node {
		out := slices.Clone(in)
		for i := range out {
			out[i] = one(out[i])
		}
		return out
	}
	switch x := n.(type) {
	case *ast.NilNode:
		c := *x
		return &c
	case *ast.IdentifierNode:
		c := *x
		return &c
	case *ast.IntegerNode:
		c := *x
		return &c
	case *ast.FloatNode:
		c := *x
		return &c
	case *ast.BoolNode:
		c := *x
		return &c
	case *ast.StringNode:
		c := *x
		return &c
	case *ast.PointerNode:
		c := *x
		return &c
	case *ast.UnaryNode:
		c := *x
		c.Node = one(c.Node)
		return &c
	case *ast.BinaryNode:
		c := *x
		c.Left, c.Right = one(c.Left), one(c.Right)
		return &c
	case *ast.ChainNode:
		c := *x
		c.Node = one(c.Node)
		return &c
	case *ast.MemberNode:
		c := *x
		c.Node, c.Property = one(c.Node), one(c.Property)
		return &c
	case *ast.CallNode:
		c := *x
		c.Callee, c.Arguments = one(c.Callee), all(c.Arguments)
		return &c
	case *ast.BuiltinNode:
		c := *x
		c.Arguments = all(c.Arguments)
		return &c
	case *ast.PredicateNode:
		c := *x
		c.Node = one(c.Node)
		return &c
	case *ast.ConditionalNode:
		c := *x
		// "a ?: b" stays one node, so that it is still recognized.
		shared := c.Cond == c.Exp1
		c.Cond, c.Exp2 = one(c.Cond), one(c.Exp2)
		if shared {
			c.Exp1 = c.Cond
		} else {
			c.Exp1 = one(c.Exp1)
		}
		return &c
	case *ast.ArrayNode:
		c := *x
		c.Nodes = all(c.Nodes)
		return &c
	default:
		return n
	}
}

// checked builds the call that replaces an access which may find nothing.
func checked(obj, key ast.Node, path string, at ast.Node) ast.Node {
	callee := &ast.IdentifierNode{Value: memberName}
	lit := &ast.StringNode{Value: path}
	for _, n := range []ast.Node{obj, key, lit, callee} {
		if n.Location() == (file.Location{}) {
			n.SetLocation(at.Location())
		}
	}
	return &ast.CallNode{Callee: callee, Arguments: []ast.Node{obj, key, lit}}
}

func describe(v value) string {
	if len(v.path) > 0 {
		return strings.Join(v.path, ".")
	}
	return "value"
}

func (w *walker) member(n *ast.Node, node *ast.MemberNode, s scope) (value, error) {
	if node.Method {
		return value{}, errAt(node, "methods cannot be called")
	}
	inner := s
	inner.optional = node.Optional
	obj, err := w.walk(&node.Node, inner)
	if err != nil {
		return value{}, err
	}
	key, err := w.walk(&node.Property, s)
	if err != nil {
		return value{}, err
	}
	w.use(key)
	name, literal := node.Property.(*ast.StringNode)

	var result value
	plain := false // the access always finds something
	kind := obj.typ.kind()
	switch kind {
	case Any:
		var path []string
		if literal && len(obj.path) > 0 {
			path = append(append(path, obj.path...), name.Value)
		}
		result = w.typed(nil, path)
		if path == nil {
			w.use(obj)
		}
	case Object:
		if !literal {
			if !obj.typ.Open {
				return value{}, errAt(node, "a computed key needs an open object, and %s is not", describe(obj))
			}
			w.use(obj)
			w.charge(s, compareSteps(key.size))
			result = w.typed(nil, nil)
			break
		}
		var path []string
		if len(obj.path) > 0 {
			path = append(append(path, obj.path...), name.Value)
		}
		f := obj.typ.Fields[name.Value]
		switch {
		case f != nil:
			result = w.typed(f.Type, path)
			plain = f.Required
		case obj.typ.Open:
			result = w.typed(obj.typ.Elem, path)
		default:
			return value{}, errAt(node, "unknown field %s of %s", name.Value, describe(obj))
		}
	case List:
		if k := key.typ.kind(); k != Int && k != Any {
			return value{}, errAt(node, "a list index must be an int")
		}
		w.use(obj)
		result = w.typed(obj.typ.Elem, nil)
	default:
		return value{}, errAt(node, "%s is %s and has no members", describe(obj), kind)
	}

	// The strings in a literal list, however deep, may be longer than those
	// of the input.
	result.size = max(result.size, obj.size)

	switch {
	case node.Optional:
		if kind == Any {
			callee := &ast.IdentifierNode{Value: guardName}
			callee.SetLocation(node.Location())
			call := &ast.CallNode{Callee: callee, Arguments: []ast.Node{node.Node}}
			call.SetLocation(node.Location())
			node.Node = call
		}
	case !plain:
		path := describe(obj) + "[...]"
		if literal {
			path = describe(obj) + "." + name.Value
		}
		ast.Patch(n, checked(node.Node, node.Property, path, node))
	}
	return result, nil
}

func (w *walker) call(node *ast.CallNode, s scope) (value, error) {
	callee, ok := node.Callee.(*ast.IdentifierNode)
	if !ok {
		return value{}, errAt(node, "only registered functions can be called, not methods or values")
	}
	fn, ok := w.env.Funcs[callee.Value]
	if !ok {
		return value{}, errAt(node, "function %s is not available", callee.Value)
	}
	literals := make([]*string, len(node.Arguments))
	longest := w.env.Limits.String
	for i := range node.Arguments {
		if lit, ok := node.Arguments[i].(*ast.StringNode); ok {
			text := lit.Value
			literals[i] = &text
		}
		v, err := w.child(&node.Arguments[i], s)
		if err != nil {
			return value{}, err
		}
		node.Arguments[i] = measured(node.Arguments[i], v)
		longest = max(longest, v.size)
	}
	weight := int64(1)
	if fn.Weight != nil {
		weight = fn.Weight(literals)
	}
	w.charge(s, mul(weight, textSteps(longest)))
	out := fn.Signature.Out(0)
	switch out.Kind().String() {
	case "bool":
		return scalar(Bool), nil
	case "string":
		return w.text(w.env.Limits.String), nil
	case "int", "int64":
		if out.PkgPath() == "" {
			return scalar(Int), nil
		}
	case "float64":
		return scalar(Float), nil
	}
	return w.typed(nil, nil), nil
}

func (w *walker) builtin(n *ast.Node, node *ast.BuiltinNode, s scope) (value, error) {
	count, ok := arity(node.Name)
	if !ok {
		return value{}, errAt(node, "function %s is not available", node.Name)
	}
	if count > 0 && len(node.Arguments) != count {
		return value{}, errAt(node, "%s takes %d argument(s)", node.Name, count)
	}
	if len(node.Arguments) == 0 {
		return value{}, errAt(node, "%s needs an argument", node.Name)
	}
	args := make([]value, len(node.Arguments))
	for i := range node.Arguments {
		inner := s
		if p, ok := node.Arguments[i].(*ast.PredicateNode); ok && i > 0 {
			inner.depth++
			if inner.depth > w.env.Limits.Depth {
				return value{}, errAt(p, "predicates nest deeper than %d", w.env.Limits.Depth)
			}
			inner.mult = mul(s.mult, w.items(args[0]))
			inner.elem, inner.elemSize = nil, args[0].size
			if args[0].typ.kind() == List {
				inner.elem = args[0].typ.Elem
			}
		}
		v, err := w.child(&node.Arguments[i], inner)
		if err != nil {
			return value{}, err
		}
		args[i] = v
	}
	first := args[0]
	switch node.Name {
	case "all", "any", "none", "one":
		return scalar(Bool), nil
	case "count":
		if len(args) == 1 {
			w.charge(s, w.items(first))
		}
		return scalar(Int), nil
	case "len":
		// Counting the runes of a string is far cheaper than the other scans.
		if first.typ.kind() == String || first.typ.kind() == Any {
			w.charge(s, textSteps(first.size)/8)
		}
		return scalar(Int), nil
	case "lower", "upper", "trim":
		w.charge(s, textSteps(first.size))
		size := first.size
		if node.Name != "trim" {
			// A few letters take more bytes in the other case.
			size = min(size, 1<<30) * 3 / 2
		}
		return w.text(size), nil
	case "hasPrefix", "hasSuffix":
		w.charge(s, compareSteps(min(first.size, args[1].size)))
		node.Arguments[0] = need(node.Arguments[0], first)
		node.Arguments[1] = need(node.Arguments[1], args[1])
		return scalar(Bool), nil
	case "int", "float":
		w.charge(s, textSteps(first.size))
		if node.Name == "int" {
			ast.Patch(n, internal(intName, node, node.Arguments[0]))
			return scalar(Int), nil
		}
		ast.Patch(n, internal(floatName, node, node.Arguments[0]))
		return scalar(Float), nil
	case "string":
		// The text of a structure has no useful bound, so there is none.
		node.Arguments[0] = need(node.Arguments[0], first)
		if k := first.typ.kind(); k == List || k == Object {
			return value{}, errAt(node, "string() takes a single value, not a list or an object")
		} else if k == Any {
			node.Arguments[0] = internal(scalarName, node, node.Arguments[0])
		}
		w.charge(s, textSteps(max(first.size, len(time.RFC3339Nano))))
		return w.text(max(first.size, w.env.Limits.String)), nil
	case "duration":
		w.charge(s, textSteps(first.size))
		return scalar(duration), nil
	case "date":
		w.charge(s, textSteps(first.size))
		return scalar(Time), nil
	case "abs":
		k := first.typ.kind()
		if overflows(k) {
			ast.Patch(n, internal(absName, node, node.Arguments[0]))
		}
		if k == Int || k == Float {
			return scalar(k), nil
		}
		return value{}, nil
	default: // min, max
		for i := range node.Arguments {
			if k := args[i].typ.kind(); k == List || k == Any {
				w.charge(s, w.items(args[i]))
			}
			node.Arguments[i] = measured(node.Arguments[i], args[i])
		}
		// An empty list has neither, and the library answers nil.
		ast.Patch(n, internal(presentName, node, node, &ast.StringNode{}))
		if k := first.typ.kind(); len(args) == 1 && (k == Int || k == Float) {
			return scalar(k), nil
		}
		return value{}, nil
	}
}

// addable reports kinds whose sum is not a string.
func addable(k Kind) bool { return k == Int || k == Float || k == Time || k == duration }

func (w *walker) binary(n *ast.Node, node *ast.BinaryNode, s scope) (value, error) {
	if err := w.unshare(node); err != nil {
		return value{}, err
	}
	left := s
	left.optional = node.Operator == "??"
	l, err := w.child(&node.Left, left)
	if err != nil {
		return value{}, err
	}
	r, err := w.child(&node.Right, s)
	if err != nil {
		return value{}, err
	}
	lk, rk := l.typ.kind(), r.typ.kind()
	items := int64(w.env.Limits.Items)
	// text is the charge of comparing the two operands, if they can be text.
	text := int64(0)
	if (lk == String || lk == Any) && (rk == String || rk == Any) {
		text = compareSteps(min(l.size, r.size))
	}
	checked := func(name string) {
		if overflows(lk, rk) {
			ast.Patch(n, internal(name, node, node.Left, node.Right))
		}
	}
	meter := func(name string) ast.Node {
		return internal(name, node, &ast.IdentifierNode{Value: meterName}, node.Left, node.Right)
	}
	switch node.Operator {
	case "==", "!=":
		w.charge(s, text)
		// Comparing with the literal nil walks nothing.
		if deep(lk) && deep(rk) && !isNil(node.Left) && !isNil(node.Right) {
			// The run counts the values it really visits.
			w.charge(s, items)
			call := meter(equalName)
			if node.Operator == "!=" {
				not := &ast.UnaryNode{Operator: "not", Node: call}
				not.SetLocation(node.Location())
				call = not
			}
			ast.Patch(n, call)
		}
		return scalar(Bool), nil
	case "and", "&&", "or", "||":
		return scalar(Bool), nil
	case "<", ">", "<=", ">=":
		w.charge(s, text)
		return scalar(Bool), nil
	case "startsWith", "endsWith":
		w.charge(s, text)
		node.Left, node.Right = need(node.Left, l), need(node.Right, r)
		return scalar(Bool), nil
	case "in":
		switch rk {
		case Object:
			w.charge(s, compareSteps(l.size))
		case List:
			count := w.items(r)
			if a, ok := node.Right.(*ast.ArrayNode); ok {
				count = int64(len(a.Nodes))
			}
			// A step per item, or more for long strings, of which the
			// input holds only so many bytes.
			w.charge(s, max(count, compareSteps(int(min(mul(count, int64(l.size)), int64(w.env.Limits.Input))))))
		default:
			w.charge(s, max(items, textSteps(w.env.Limits.String), compareSteps(int(min(mul(items, int64(l.size)), int64(w.env.Limits.Input))))))
		}
		node.Left, node.Right = need(node.Left, l), need(node.Right, r)
		if deep(lk) && (rk == List || rk == Any) {
			ast.Patch(n, meter(inName))
		}
		return scalar(Bool), nil
	case "contains":
		w.charge(s, textSteps(l.size))
		node.Left, node.Right = need(node.Left, l), need(node.Right, r)
		return scalar(Bool), nil
	case "matches":
		pattern, ok := node.Right.(*ast.StringNode)
		if !ok {
			return value{}, errAt(node, "the pattern of matches must be a string literal")
		}
		size, err := instructions(pattern.Value)
		if err != nil {
			return value{}, errAt(node, "the pattern is not a regular expression: %v", err)
		}
		if size > MaxPatternInstructions {
			return value{}, errAt(node, "the pattern compiles to more than %d instructions", MaxPatternInstructions)
		}
		w.charge(s, patternSteps(l.size, size))
		node.Left = need(node.Left, l)
		return scalar(Bool), nil
	case "+":
		if addable(lk) && addable(rk) {
			checked(addName)
			return arithmetic(lk, rk), nil
		}
		size := min(l.size+r.size, 1<<30)
		w.charge(s, textSteps(size))
		if lk == String || rk == String {
			return w.text(size), nil
		}
		checked(addName)
		return value{size: size}, nil
	case "-":
		checked(subName)
		if lk == Time && rk == Time {
			return scalar(duration), nil
		}
		return arithmetic(lk, rk), nil
	case "*":
		checked(mulName)
		return arithmetic(lk, rk), nil
	case "%":
		return arithmetic(lk, rk), nil
	case "/", "**", "^":
		return scalar(Float), nil
	case "??":
		return either(l, r), nil
	case "..":
		return value{}, errAt(node, "ranges are not supported")
	default:
		return value{}, errAt(node, "operator %s is not supported", node.Operator)
	}
}

func arithmetic(l, r Kind) value {
	switch {
	case l == Int && r == Int:
		return scalar(Int)
	case (l == Float && (r == Float || r == Int)) || (l == Int && r == Float):
		return scalar(Float)
	case l == Time || r == Time:
		return scalar(Time)
	case l == duration || r == duration:
		return scalar(duration)
	}
	return value{}
}
