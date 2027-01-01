package exprvm

import (
	"fmt"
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
	typ  *Type
	size int      // upper bound of the length in bytes, if a string
	path []string // set while the node is a plain attribute path
}

type scope struct {
	depth    int
	mult     int64 // how often the node can run
	elem     *Type // item of the innermost predicate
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

// textSteps is the charge of an operation that scans size bytes: with the step
// of its iteration, 2,000 for the default 4 KiB string.
func textSteps(size int) int64 { return max(1, int64(size)*1000/2048-1) }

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

func (w *walker) walk(n *ast.Node, s scope) (value, error) {
	w.nodes++
	if w.nodes > w.env.Limits.Nodes {
		return value{}, errAt(*n, "expression has more than %d nodes", w.env.Limits.Nodes)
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
			return value{typ: v.typ}, nil
		}
		return scalar(Bool), nil
	case *ast.BinaryNode:
		return w.binary(node, s)
	case *ast.ChainNode:
		s.optional = optional
		return w.walk(&node.Node, s)
	case *ast.MemberNode:
		return w.member(n, node, s)
	case *ast.CallNode:
		return w.call(node, s)
	case *ast.BuiltinNode:
		return w.builtin(node, s)
	case *ast.PredicateNode:
		v, err := w.child(&node.Node, s)
		return v, err
	case *ast.PointerNode:
		if node.Name != "" {
			return value{}, errAt(node, "#%s is not supported", node.Name)
		}
		return w.typed(s.elem, nil), nil
	case *ast.ConditionalNode:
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
		}
		return value{typ: &Type{Kind: List, Elem: elem.typ}, size: elem.size}, nil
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

// either is the value of a node that yields a or b.
func either(a, b value) value {
	out := value{size: max(a.size, b.size)}
	if a.typ.kind() == b.typ.kind() && a.typ.kind() != Object && a.typ.kind() != List {
		out.typ = a.typ
	}
	return out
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
	for i := range node.Arguments {
		if _, err := w.child(&node.Arguments[i], s); err != nil {
			return value{}, err
		}
	}
	w.charge(s, textSteps(w.env.Limits.String))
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

func (w *walker) builtin(node *ast.BuiltinNode, s scope) (value, error) {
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
			items := int64(w.env.Limits.Items)
			// A literal list may be longer than a small input limit.
			if a, ok := node.Arguments[0].(*ast.ArrayNode); ok {
				items = max(items, int64(len(a.Nodes)))
			}
			inner.mult = mul(s.mult, items)
			inner.elem = nil
			if args[0].typ.kind() == List {
				inner.elem = args[0].typ.Elem
			}
			w.charge(inner, 1)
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
			w.charge(s, int64(w.env.Limits.Items))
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
		return w.text(first.size), nil
	case "hasPrefix", "hasSuffix":
		return scalar(Bool), nil
	case "int", "float":
		w.charge(s, textSteps(first.size))
		if node.Name == "int" {
			return scalar(Int), nil
		}
		return scalar(Float), nil
	case "string":
		switch first.typ.kind() {
		case String, Int, Float, Bool, Time, duration:
			w.charge(s, textSteps(max(first.size, len(time.RFC3339Nano))))
		default:
			w.charge(s, mul(int64(w.env.Limits.Items), textSteps(w.env.Limits.String)))
		}
		return w.text(max(first.size, w.env.Limits.String)), nil
	case "duration":
		w.charge(s, textSteps(first.size))
		return scalar(duration), nil
	case "date":
		w.charge(s, textSteps(first.size))
		return scalar(Time), nil
	default: // abs, min, max
		if node.Name != "abs" {
			w.charge(s, int64(w.env.Limits.Items))
		}
		if k := first.typ.kind(); len(args) == 1 && (k == Int || k == Float) {
			return scalar(k), nil
		}
		return value{}, nil
	}
}

// addable reports kinds whose sum is not a string.
func addable(k Kind) bool { return k == Int || k == Float || k == Time || k == duration }

func (w *walker) binary(node *ast.BinaryNode, s scope) (value, error) {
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
	switch node.Operator {
	case "==", "!=":
		cheap := func(k Kind) bool { return k != Any && k != Object && k != List }
		if !cheap(lk) && !cheap(rk) {
			w.charge(s, items)
		}
		return scalar(Bool), nil
	case "and", "&&", "or", "||", "<", ">", "<=", ">=", "startsWith", "endsWith":
		return scalar(Bool), nil
	case "in":
		switch rk {
		case Object:
		case List:
			if a, ok := node.Right.(*ast.ArrayNode); ok {
				w.charge(s, int64(len(a.Nodes)))
			} else {
				w.charge(s, items)
			}
		default:
			w.charge(s, max(items, textSteps(w.env.Limits.String)))
		}
		return scalar(Bool), nil
	case "contains":
		w.charge(s, textSteps(l.size))
		return scalar(Bool), nil
	case "matches":
		if _, ok := node.Right.(*ast.StringNode); !ok {
			return value{}, errAt(node, "the pattern of matches must be a string literal")
		}
		w.charge(s, textSteps(l.size))
		return scalar(Bool), nil
	case "+":
		if addable(lk) && addable(rk) {
			return arithmetic(lk, rk), nil
		}
		size := min(l.size+r.size, 1<<30)
		w.charge(s, textSteps(size))
		if lk == String || rk == String {
			return w.text(size), nil
		}
		return value{size: size}, nil
	case "-":
		if lk == Time && rk == Time {
			return scalar(duration), nil
		}
		return arithmetic(lk, rk), nil
	case "*", "%":
		return arithmetic(lk, rk), nil
	case "/", "**", "^":
		return scalar(Float), nil
	case "??":
		out := either(l, r)
		if lk == Any {
			out = value{size: max(l.size, r.size)}
		} else if lk == rk || rk == Any {
			out.typ = l.typ
		}
		return out, nil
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
