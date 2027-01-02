package egress

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/parser"

	policy "github.com/aurimasniekis/go-x/policy/core"
)

var errHostForm = errors.New("destination.host cannot equal this: write a host in lower case, without a trailing dot or a port")

// hostLiterals finds literals compared with destination.host that the host can
// never equal: it is lower case, without a trailing dot or a port. A deny with
// one would silently deny nothing. The host is also found behind ?. and ??.
type hostLiterals struct{ err error }

// Visit implements ast.Visitor.
func (h *hostLiterals) Visit(n *ast.Node) {
	switch x := (*n).(type) {
	case *ast.BinaryNode:
		switch x.Operator {
		case "==", "!=":
			h.compare(x.Left, x.Right, normalHost)
			h.compare(x.Right, x.Left, normalHost)
		case "in":
			if list, ok := x.Right.(*ast.ArrayNode); ok {
				for _, item := range list.Nodes {
					h.compare(x.Left, item, normalHost)
				}
			}
		case "startsWith", "contains":
			h.compare(x.Left, x.Right, lowerCase)
		case "endsWith":
			h.compare(x.Left, x.Right, endOfHost)
		}
	case *ast.CallNode:
		if name, ok := x.Callee.(*ast.IdentifierNode); ok && len(x.Arguments) == 2 {
			switch name.Value {
			case policy.FuncHostMatches:
				h.compare(x.Arguments[1], x.Arguments[0], normalPattern)
			case policy.FuncGlob:
				h.compare(x.Arguments[1], x.Arguments[0], endOfHost)
			}
		}
	}
}

// compare checks literal, if host is destination.host and literal is a string.
func (h *hostLiterals) compare(host, literal ast.Node, normal func(string) bool) {
	member, ok := unguarded(host).(*ast.MemberNode)
	if !ok {
		return
	}
	of, isName := member.Node.(*ast.IdentifierNode)
	property, isString := member.Property.(*ast.StringNode)
	if !isName || !isString || of.Value != "destination" || property.Value != "host" {
		return
	}
	if s, ok := literal.(*ast.StringNode); ok && h.err == nil && !normal(s.Value) {
		h.err = fmt.Errorf("%w: %q", errHostForm, s.Value)
	}
}

// unguarded returns what destination?.host and destination.host ?? "" read.
func unguarded(n ast.Node) ast.Node {
	for {
		switch x := n.(type) {
		case *ast.ChainNode:
			n = x.Node
		case *ast.BinaryNode:
			if x.Operator != "??" {
				return n
			}
			n = x.Left
		default:
			return n
		}
	}
}

func lowerCase(s string) bool { return s == strings.ToLower(s) }

// endOfHost reports whether a host can end in s.
func endOfHost(s string) bool { return lowerCase(s) && !strings.HasSuffix(s, ".") }

// normalHost reports whether a host can equal s. "" is allowed: comparing with
// it is not a mistake about the form of a name.
func normalHost(s string) bool {
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.Zone() == "" && ip.String() == s
	}
	name, ok := hostName(s)
	return s == "" || ok && name == s
}

// normalPattern reports whether a hostMatches pattern can match a host.
func normalPattern(s string) bool {
	if rest, wild := strings.CutPrefix(s, "*."); wild {
		name, ok := hostName(rest)
		return ok && name == rest
	}
	return normalHost(s)
}

// namesConnect reports whether an expression compares action with
// network.connect.
func namesConnect(source string) bool { return namesAction(source, ActionConnect) }

// namesAction reports whether an expression compares action with name, by == or
// in.
func namesAction(source, name string) bool {
	tree, err := parser.Parse(source)
	if err != nil {
		return false
	}
	v := actionFinder{name: name}
	ast.Walk(&tree.Node, &v)
	return v.found
}

type actionFinder struct {
	name  string
	found bool
}

// Visit implements ast.Visitor.
func (f *actionFinder) Visit(n *ast.Node) {
	x, ok := (*n).(*ast.BinaryNode)
	if !ok {
		return
	}
	isAction := func(n ast.Node) bool {
		id, ok := n.(*ast.IdentifierNode)
		return ok && id.Value == "action"
	}
	isName := func(n ast.Node) bool {
		s, ok := n.(*ast.StringNode)
		return ok && s.Value == f.name
	}
	switch x.Operator {
	case "==":
		f.found = f.found || isAction(x.Left) && isName(x.Right) || isAction(x.Right) && isName(x.Left)
	case "in":
		list, isList := x.Right.(*ast.ArrayNode)
		f.found = f.found || isList && isAction(x.Left) && slices.ContainsFunc(list.Nodes, isName)
	}
}

// requiresWebSocket reports a condition that holds only for a WebSocket upgrade
// in the plain way: request.websocket is one of the terms joined by "and".
func requiresWebSocket(source string) bool {
	tree, err := parser.Parse(source)
	return err == nil && websocketTerm(tree.Node)
}

func websocketTerm(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.BinaryNode:
		return (x.Operator == "&&" || x.Operator == "and") && (websocketTerm(x.Left) || websocketTerm(x.Right))
	case *ast.MemberNode:
		of, isName := x.Node.(*ast.IdentifierNode)
		property, isString := x.Property.(*ast.StringNode)
		return isName && isString && of.Value == "request" && property.Value == "websocket"
	}
	return false
}
