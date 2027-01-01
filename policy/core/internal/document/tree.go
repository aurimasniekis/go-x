package document

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Kind is the kind of a value in a document.
type Kind uint8

// The kinds of a Node.
const (
	Object Kind = iota + 1
	Array
	String
	Number
	Boolean
	Null
)

// style is how a string is written.
type style uint8

const (
	plain style = iota
	singleQuoted
	doubleQuoted // every JSON string
	block        // literal or folded
)

// Node is a value and where it is written. Line and Column start at 1; Column
// counts characters.
type Node struct {
	Kind         Kind
	Line, Column int
	// Text is the value of a string, and of a number in a JSON tree the number
	// as written.
	Text     string
	Integer  bool // a Number without fraction or exponent
	Members  []Member
	Elements []*Node
	style    style
}

// Member is one member of an object. Line and Column are those of its name.
type Member struct {
	Name         string
	Line, Column int
	Value        *Node
}

// Member returns the member of that name, or nil.
func (n *Node) Member(name string) *Member {
	for i := range n.Members {
		if n.Members[i].Name == name {
			return &n.Members[i]
		}
	}
	return nil
}

// Tree is a document with positions.
type Tree struct {
	Root  *Node
	lines []string // without their breaks
}

// Pointer appends one reference token to a JSON Pointer.
func Pointer(base, token string) string {
	return base + "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(token)
}

// Place is where a value is in a document, as the tokens that lead to it; nil
// is the whole document. Its JSON Pointer is written only when there is
// something to report: writing one for every value costs the square of the
// document, as when a long key holds a long list.
type Place struct {
	up    *Place
	name  string
	index int // of an item; -1 for a member
}

// Member is the place of that member of p.
func (p *Place) Member(name string) Place { return Place{up: p, name: name, index: -1} }

// Item is the place of that item of p.
func (p *Place) Item(i int) Place { return Place{up: p, index: i} }

// Pointer returns the JSON Pointer of p.
func (p *Place) Pointer() string {
	var chain []*Place
	for ; p != nil; p = p.up {
		chain = append(chain, p)
	}
	escape := strings.NewReplacer("~", "~0", "/", "~1")
	var b strings.Builder
	for _, at := range slices.Backward(chain) {
		b.WriteByte('/')
		if at.index < 0 {
			_, _ = escape.WriteString(&b, at.name)
		} else {
			b.WriteString(strconv.Itoa(at.index))
		}
	}
	return b.String()
}

// Find returns where the value at the JSON Pointer is, and its node. Where the
// document does not have it, that is the position of the nearest value around
// it, and a nil node. A nil Tree has no positions.
func (t *Tree) Find(pointer string) (line, column int, node *Node) {
	if t == nil || t.Root == nil {
		return 0, 0, nil
	}
	at := t.Root
	rest, more := strings.CutPrefix(pointer, "/")
	for more {
		var token string
		token, rest, more = strings.Cut(rest, "/")
		token = strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
		var next *Node
		switch at.Kind {
		case Object:
			if m := at.Member(token); m != nil {
				next = m.Value
			}
		case Array:
			if i, err := strconv.Atoi(token); err == nil && i >= 0 && i < len(at.Elements) {
				next = at.Elements[i]
			}
		case String, Number, Boolean, Null:
		}
		if next == nil {
			return at.Line, at.Column, nil
		}
		at = next
	}
	return at.Line, at.Column, at
}

// list collects problems up to MaxProblems.
type list []Problem

func (l *list) add(line, column int, path, message string) {
	if !l.full() {
		*l = append(*l, Problem{Path: path, Line: line, Column: column, Message: message})
	}
}

// addAt is add for a place, whose pointer is written only if it is kept.
func (l *list) addAt(line, column int, at *Place, message string) {
	if !l.full() {
		l.add(line, column, at.Pointer(), message)
	}
}

func (l *list) full() bool { return len(*l) >= MaxProblems }

const bom = "\xef\xbb\xbf"

// breaks splits YAML at the line breaks its parser counts.
var breaks = regexp.MustCompile("\r\n|\r|\n|" + string(rune(0x85)) + "|" + string(rune(0x2028)) + "|" + string(rune(0x2029)))

// JSONTree reads one JSON value. With a problem there is no tree.
func JSONTree(data []byte) (*Tree, []Problem) {
	var problems list
	if len(data) > MaxBytes {
		problems.add(0, 0, "", "the document is over "+strconv.Itoa(MaxBytes)+" bytes")
		return nil, problems
	}
	r := &jsonReader{data: data, dec: jsontext.NewDecoder(bytes.NewReader(data)), line: 1, column: 1}
	root, err := r.value(0)
	if err == nil {
		line, column := r.next()
		switch _, next := r.dec.ReadToken(); {
		case errors.Is(next, io.EOF):
		case next == nil:
			problems.add(line, column, "", "only one JSON value is allowed")
			return nil, problems
		default:
			err = next
		}
	}
	if err != nil {
		offset, message, path := int(r.dec.InputOffset()), "this is not valid JSON", ""
		if se, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
			offset, path = int(se.ByteOffset), string(se.JSONPointer)
			if errors.Is(err, jsontext.ErrDuplicateName) {
				message = "duplicate member name"
			}
		} else if d, ok := errors.AsType[detail](err); ok {
			message = string(d)
		}
		line, column := position(data, offset)
		problems.add(line, column, path, message)
		return nil, problems
	}
	return &Tree{Root: root, lines: strings.Split(string(data), "\n")}, nil
}

// position is the line and column of a byte offset.
func position(data []byte, offset int) (line, column int) {
	before := data[:max(0, min(offset, len(data)))]
	start := bytes.LastIndexByte(before, '\n') + 1
	return bytes.Count(before, []byte("\n")) + 1, utf8.RuneCount(before[start:]) + 1
}

type jsonReader struct {
	data         []byte
	dec          *jsontext.Decoder
	offset       int // what line and column are of
	line, column int
}

// next is the position of the token that follows.
func (r *jsonReader) next() (line, column int) {
	start := int(r.dec.InputOffset())
	for start < len(r.data) && strings.IndexByte(" \t\r\n,:", r.data[start]) >= 0 {
		start++
	}
	for r.offset < start {
		c, n := utf8.DecodeRune(r.data[r.offset:])
		r.offset += n
		if c == '\n' {
			r.line, r.column = r.line+1, 1
		} else {
			r.column++
		}
	}
	return r.line, r.column
}

func (r *jsonReader) value(depth int) (*Node, error) {
	if depth > maxYAMLDepth {
		return nil, detail("nested too deeply")
	}
	kind := r.dec.PeekKind()
	n := &Node{style: doubleQuoted}
	n.Line, n.Column = r.next()
	if kind == '0' {
		b, err := r.dec.ReadValue()
		if err != nil {
			return nil, err //nolint:wrapcheck // only its position is used
		}
		n.Kind, n.Integer, n.Text = Number, !bytes.ContainsAny(b, ".eE"), string(b)
		return n, nil
	}
	token, err := r.dec.ReadToken()
	if err != nil {
		return nil, err //nolint:wrapcheck // only its position is used
	}
	switch token.Kind() {
	case '"':
		n.Kind, n.Text = String, token.String()
	case 't', 'f':
		n.Kind = Boolean
	case 'n':
		n.Kind = Null
	case '{':
		n.Kind = Object
		for r.dec.PeekKind() != '}' {
			var m Member
			m.Line, m.Column = r.next()
			name, err := r.dec.ReadToken()
			if err != nil {
				return nil, err //nolint:wrapcheck // only its position is used
			}
			m.Name = name.String()
			if m.Value, err = r.value(depth + 1); err != nil {
				return nil, err
			}
			n.Members = append(n.Members, m)
		}
		_, err = r.dec.ReadToken()
	case '[':
		n.Kind = Array
		for r.dec.PeekKind() != ']' {
			e, err := r.value(depth + 1)
			if err != nil {
				return nil, err
			}
			n.Elements = append(n.Elements, e)
		}
		_, err = r.dec.ReadToken()
	default:
		return nil, detail("this is not valid JSON")
	}
	return n, err //nolint:wrapcheck // only its position is used
}

// parserProblems are the messages of the YAML library whose line is not
// reliable: it counts them from 0, and from either of two places.
func parserProblems() []string {
	return []string{
		"did not find expected <", "did not find expected node content", "did not find expected '-' indicator",
		"did not find expected key", "did not find expected ',' or", "found undefined tag handle",
		"found duplicate %", "found incompatible YAML document",
	}
}

var yamlLine = regexp.MustCompile(`^yaml: (?:line ([0-9]+): )?`)

func yamlSyntax(err error) (line int, message string) {
	message = err.Error()
	m := yamlLine.FindStringSubmatch(message)
	if m == nil {
		return 0, "this is not valid YAML"
	}
	message = message[len(m[0]):]
	line, convErr := strconv.Atoi(m[1])
	if convErr != nil {
		line = 0
	}
	for _, p := range parserProblems() {
		if strings.HasPrefix(message, p) {
			line = 0
		}
	}
	// A name the document chose is not repeated.
	if strings.HasPrefix(message, "unknown anchor") {
		message = "unknown anchor"
	}
	return line, message
}

// YAMLTree reads one YAML document and lists every breach of the restrictions
// of ToJSON. A tree with problems is incomplete only below them.
func YAMLTree(data []byte) (*Tree, []Problem) {
	var problems list
	if len(data) > MaxBytes {
		problems.add(0, 0, "", "the document is over "+strconv.Itoa(MaxBytes)+" bytes")
		return nil, problems
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, extra yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			problems.add(0, 0, "", "empty YAML document")
		} else {
			line, message := yamlSyntax(err)
			problems.add(line, 0, "", message)
		}
		return nil, problems
	}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			line, message := yamlSyntax(err)
			problems.add(line, 0, "", message)
		} else {
			problems.add(extra.Line, extra.Column, "", "only one YAML document is allowed")
		}
	}
	if len(doc.Content) != 1 {
		problems.add(0, 0, "", "empty YAML document")
		return nil, problems
	}
	root := yamlNode(doc.Content[0], nil, 0, &problems)
	return &Tree{Root: root, lines: breaks.Split(strings.TrimPrefix(string(data), bom), -1)}, problems
}

// yamlNode converts n, which is at path, and reports what yamlValue refuses
// without repeating any value.
func yamlNode(n *yaml.Node, path *Place, depth int, problems *list) *Node {
	out := &Node{Line: n.Line, Column: n.Column}
	fail := func(message string) { problems.addAt(n.Line, n.Column, path, message) }
	switch {
	case depth > maxYAMLDepth:
		fail("nested too deeply")
		return out
	case n.Kind == yaml.AliasNode || n.Anchor != "":
		fail("anchors and aliases are not allowed")
		return out
	case n.Style&yaml.TaggedStyle != 0:
		fail("explicit tags are not allowed")
		return out
	}
	switch n.Kind {
	case yaml.MappingNode:
		out.Kind = Object
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content) && len(*problems) < MaxProblems; i += 2 {
			k := n.Content[i]
			switch {
			case k.Tag == "!!merge":
				problems.addAt(k.Line, k.Column, path, "merge keys are not allowed")
				continue
			case k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Anchor != "" || k.Style&yaml.TaggedStyle != 0:
				problems.addAt(k.Line, k.Column, path, "keys must be strings")
				continue
			case seen[k.Value]:
				at := path.Member(k.Value)
				problems.addAt(k.Line, k.Column, &at, "duplicate key")
				continue
			}
			seen[k.Value] = true
			at := path.Member(k.Value)
			value := yamlNode(n.Content[i+1], &at, depth+1, problems)
			out.Members = append(out.Members, Member{Name: k.Value, Line: k.Line, Column: k.Column, Value: value})
		}
	case yaml.SequenceNode:
		out.Kind = Array
		for i, c := range n.Content {
			at := path.Item(i)
			out.Elements = append(out.Elements, yamlNode(c, &at, depth+1, problems))
		}
	case yaml.ScalarNode:
		yamlScalar(n, out, fail)
	default:
		fail("unsupported YAML")
	}
	return out
}

func yamlScalar(n *yaml.Node, out *Node, fail func(string)) {
	switch {
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		out.style = block
	case n.Style&yaml.DoubleQuotedStyle != 0:
		out.style = doubleQuoted
	case n.Style&yaml.SingleQuotedStyle != 0:
		out.style = singleQuoted
	}
	switch n.Tag {
	case "!!str":
		out.Kind, out.Text = String, n.Value
	case "!!null":
		out.Kind = Null
	case "!!bool":
		out.Kind = Boolean
		if _, err := strconv.ParseBool(n.Value); err != nil {
			fail("write true or false, or quote the value")
		}
	case "!!int":
		out.Kind, out.Integer = Number, true
		if _, err := strconv.ParseInt(n.Value, 10, 64); err != nil || !jsonInt.MatchString(n.Value) {
			fail("this is not a plain decimal integer in range; quote it if it is text")
		}
	case "!!float":
		out.Kind = Number
		if _, err := strconv.ParseFloat(n.Value, 64); err != nil || !jsonFloat.MatchString(n.Value) {
			fail("this is not a plain finite number; quote it if it is text")
		}
	default:
		fail("this would not be read as text; quote it")
	}
}
