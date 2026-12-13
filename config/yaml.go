package config

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// decodeYAML applies one YAML document to root.
func (l *loader) decodeYAML(name string, data []byte, root reflect.Value) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if !errors.Is(err, io.EOF) {
			l.syntax(name, err)
		}
		return
	}
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case err == nil:
		line := extra.Line
		if len(extra.Content) > 0 {
			line = extra.Content[0].Line
		}
		l.fail(Source{Layer: LayerFile, Name: name, Line: line}, "",
			newError(ErrSyntax, nil, "only one YAML document is allowed"))
	case !errors.Is(err, io.EOF):
		l.syntax(name, err)
	}
	if len(doc.Content) == 0 {
		return
	}
	top := resolve(doc.Content[0])
	if isNull(top) {
		return
	}
	w := &walker{l: l, file: name, budget: 10*len(data) + 10000, active: map[*yaml.Node]bool{}}
	w.structValue(top, root, "", true)
}

// syntax reports a YAML parse error, moving "line N:" into the source.
func (l *loader) syntax(name string, err error) {
	msg := strings.TrimPrefix(err.Error(), "yaml: ")
	src := Source{Layer: LayerFile, Name: name}
	if rest, ok := strings.CutPrefix(msg, "line "); ok {
		if num, text, ok := strings.Cut(rest, ": "); ok {
			if n, err := strconv.Atoi(num); err == nil {
				src.Line, msg = n, text
			}
		}
	}
	l.fail(src, "", newError(ErrSyntax, err, "invalid YAML: %s", msg))
}

// maxDepth is the deepest nesting of mappings, lists and merges the walker
// follows. Real configuration is a few levels deep; the limit keeps a
// crafted file (an alias that contains itself) from exhausting the stack.
const maxDepth = 100

// walker decodes YAML nodes into values strictly. budget bounds the nodes
// it visits, so aliases and merge keys cannot make it expand a small file
// exponentially; depth and active bound its recursion.
type walker struct {
	l       *loader
	file    string
	budget  int
	stopped bool
	depth   int
	// active holds the mappings whose merge keys are being expanded, to
	// refuse a mapping that merges itself.
	active map[*yaml.Node]bool
}

// enter descends one level and reports whether decoding goes on. Callers
// that get true must call leave.
func (w *walker) enter(n *yaml.Node) bool {
	if w.stopped {
		return false
	}
	if w.depth >= maxDepth {
		w.stopped = true
		w.fail(n, "", newError(ErrSyntax, nil, "the document is nested too deeply (more than %d levels; an alias may contain itself)", maxDepth))
		return false
	}
	w.depth++
	return true
}

func (w *walker) leave() { w.depth-- }

// step spends one unit of the budget and reports whether decoding goes on.
func (w *walker) step(n *yaml.Node) bool {
	if w.stopped {
		return false
	}
	w.budget--
	if w.budget < 0 {
		w.stopped = true
		w.fail(n, "", newError(ErrSyntax, nil, "the document expands to too many values (aliases or merge keys)"))
		return false
	}
	return true
}

func (w *walker) src(n *yaml.Node) Source {
	return Source{Layer: LayerFile, Name: w.file, Line: n.Line}
}

func (w *walker) fail(n *yaml.Node, key string, err error) {
	w.l.fail(w.src(n), key, err)
}

func resolve(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

// describe names a node's kind for error messages, never its value.
func describe(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	case yaml.DocumentNode, yaml.AliasNode:
		return "a document"
	case yaml.ScalarNode:
	}
	switch n.ShortTag() {
	case "!!str":
		return "a string"
	case "!!int":
		return "an integer"
	case "!!float":
		return "a number"
	case "!!bool":
		return "a boolean"
	case "!!null":
		return "null"
	default:
		return "a value"
	}
}

type pair struct{ k, v *yaml.Node }

// pairs returns a mapping's key/value pairs, expanding merge keys (<<) so
// that later pairs override earlier ones: merged mappings first (the last
// merged first), then the mapping's own pairs.
func (w *walker) pairs(n *yaml.Node, key string) ([]pair, bool) {
	n = resolve(n)
	if !w.step(n) || !w.enter(n) {
		return nil, false
	}
	defer w.leave()
	if n.Kind != yaml.MappingNode {
		w.fail(n, key, invalidf("expected a mapping, got %s", describe(n)))
		return nil, false
	}
	if w.active[n] {
		w.fail(n, key, newError(ErrSyntax, nil, "a mapping merges itself (<<) through an alias"))
		return nil, false
	}
	w.active[n] = true
	defer delete(w.active, n)
	var merged [][]pair
	var own []pair
	ok := true
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !w.step(k) {
			return nil, false
		}
		if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!merge" {
			if k.Kind == yaml.ScalarNode {
				if seen[k.Value] {
					w.fail(k, joinKey(key, k.Value), newError(ErrSyntax, nil, "duplicate key"))
					ok = false
					continue
				}
				seen[k.Value] = true
			}
			own = append(own, pair{k, v})
			continue
		}
		src := resolve(v)
		items := []*yaml.Node{src}
		if src.Kind == yaml.SequenceNode {
			items = src.Content
		}
		for _, item := range items {
			if resolve(item).Kind != yaml.MappingNode {
				w.fail(item, key, invalidf("a merge (<<) needs a mapping or a list of mappings, got %s", describe(resolve(item))))
				ok = false
				continue
			}
			p, pok := w.pairs(item, key)
			ok = ok && pok
			merged = append(merged, p)
		}
	}
	var all []pair
	for _, m := range slices.Backward(merged) {
		all = append(all, m...)
	}
	all = append(all, own...)
	// Merging is shallow, as in YAML: the last pair for a key replaces the
	// earlier ones whole, so a shadowed value is neither decoded nor merged
	// into the value that shadows it.
	last := make(map[string]int, len(all))
	for i, p := range all {
		if p.k.Kind == yaml.ScalarNode {
			last[p.k.Value] = i
		}
	}
	out := all[:0:0]
	for i, p := range all {
		if p.k.Kind != yaml.ScalarNode || last[p.k.Value] == i {
			out = append(out, p)
		}
	}
	return out, ok
}

// structValue decodes a mapping into struct v. When top is set, v is a
// schema group: its keys record their sources.
func (w *walker) structValue(n *yaml.Node, v reflect.Value, prefix string, top bool) bool {
	ps, ok := w.pairs(n, strings.TrimSuffix(prefix, "."))
	if !ok && ps == nil {
		return false
	}
	sfs, err := structFields(v.Type())
	if err != nil {
		w.fail(n, strings.TrimSuffix(prefix, "."), err)
		return false
	}
	byName := make(map[string]int, len(sfs))
	for i := range sfs {
		byName[sfs[i].name] = i
	}
	for _, p := range ps {
		if p.k.Kind != yaml.ScalarNode {
			w.fail(p.k, strings.TrimSuffix(prefix, "."), invalidf("keys must be strings, got %s", describe(p.k)))
			ok = false
			continue
		}
		key := prefix + p.k.Value
		i, found := byName[p.k.Value]
		if !found {
			w.fail(p.k, key, newError(ErrUnknownKey, nil, "unknown key"))
			ok = false
			continue
		}
		val := resolve(p.v)
		if isNull(val) {
			continue
		}
		fv := v.FieldByIndex(sfs[i].index)
		if top && isGroup(fv.Type()) {
			ok = w.structValue(val, fv, key+".", true) && ok
			continue
		}
		if w.value(val, fv, key, top) {
			if top {
				w.l.sources[key] = w.src(p.k)
			}
		} else {
			ok = false
		}
	}
	return ok
}

// value decodes n into v. direct marks a schema key itself (not a value
// inside a list or map), whose secret references wait for the other layers.
func (w *walker) value(n *yaml.Node, v reflect.Value, key string, direct bool) bool {
	n = resolve(n)
	if !w.step(n) || !w.enter(n) {
		return false
	}
	defer w.leave()
	t := v.Type()
	switch {
	case isSecret(t):
		return w.secret(n, v, key, direct)
	case implementsYAML(t):
		if err := n.Decode(v.Addr().Interface()); err != nil {
			w.fail(n, key, newError(ErrInvalidValue, err, "%s", strings.TrimPrefix(err.Error(), "yaml: ")))
			return false
		}
		return true
	case t.Kind() == reflect.Pointer:
		if isNull(n) {
			v.SetZero()
			return true
		}
		p := reflect.New(t.Elem())
		if !w.value(n, p.Elem(), key, direct) {
			return false
		}
		v.Set(p)
		return true
	case parsesScalar(t), isBytes(t):
		if n.Kind != yaml.ScalarNode {
			w.fail(n, key, invalidf("expected %s, got %s", article(typeName(t)), describe(n)))
			return false
		}
		if isNull(n) {
			v.SetZero()
			return true
		}
		if err := setString(v, n.Value); err != nil {
			w.fail(n, key, err)
			return false
		}
		return true
	}
	switch t.Kind() {
	case reflect.Struct:
		if isNull(n) {
			v.SetZero()
			return true
		}
		return w.structValue(n, v, key+".", false)
	case reflect.Slice, reflect.Array:
		return w.list(n, v, key)
	case reflect.Map:
		return w.mapValue(n, v, key)
	case reflect.Interface:
		if err := n.Decode(v.Addr().Interface()); err != nil {
			w.fail(n, key, newError(ErrInvalidValue, err, "%s", strings.TrimPrefix(err.Error(), "yaml: ")))
			return false
		}
		return true
	default:
		w.fail(n, key, invalidf("unsupported type %s", t))
		return false
	}
}

func (w *walker) list(n *yaml.Node, v reflect.Value, key string) bool {
	t := v.Type()
	if isNull(n) {
		v.SetZero()
		return true
	}
	if n.Kind != yaml.SequenceNode {
		w.fail(n, key, invalidf("expected a list, got %s", describe(n)))
		return false
	}
	var list reflect.Value
	if t.Kind() == reflect.Array {
		if len(n.Content) > t.Len() {
			w.fail(n, key, invalidf("expected at most %d items, got %d", t.Len(), len(n.Content)))
			return false
		}
		list = reflect.New(t).Elem()
	} else {
		list = reflect.MakeSlice(t, len(n.Content), len(n.Content))
	}
	ok := true
	for i, item := range n.Content {
		ok = w.value(item, list.Index(i), key+"["+strconv.Itoa(i)+"]", false) && ok
	}
	if ok {
		v.Set(list)
	}
	return ok
}

func (w *walker) mapValue(n *yaml.Node, v reflect.Value, key string) bool {
	t := v.Type()
	if isNull(n) {
		v.SetZero()
		return true
	}
	if t.Key().Kind() != reflect.String {
		w.fail(n, key, invalidf("unsupported map key type %s", t.Key()))
		return false
	}
	ps, ok := w.pairs(n, key)
	if !ok && ps == nil {
		return false
	}
	m := reflect.MakeMapWithSize(t, len(ps))
	for _, p := range ps {
		if p.k.Kind != yaml.ScalarNode {
			w.fail(p.k, key, invalidf("keys must be strings, got %s", describe(p.k)))
			ok = false
			continue
		}
		elem := reflect.New(t.Elem()).Elem()
		if !w.value(p.v, elem, key+"."+p.k.Value, false) {
			ok = false
			continue
		}
		m.SetMapIndex(reflect.ValueOf(p.k.Value).Convert(t.Key()), elem)
	}
	if ok {
		v.Set(m)
	}
	return ok
}

// secret decodes a secret reference. Direct keys wait for the other layers;
// secrets inside lists and maps are resolved at once.
func (w *walker) secret(n *yaml.Node, v reflect.Value, key string, direct bool) bool {
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
		w.fail(n, key, invalidf("expected a secret reference (file:<path> or env:<NAME>), got %s", describe(n)))
		return false
	}
	if !isRef(n.Value) {
		msg := "a secret must not be written in the file; use file:<path> or env:<NAME>"
		if f, ok := w.l.s.byKey[key]; ok && direct && f.Env != "" {
			msg += ", or set " + f.Env + " or " + f.Env + "_FILE"
		}
		w.fail(n, key, newError(ErrInlineSecret, nil, "%s", msg))
		return false
	}
	if direct {
		w.l.setSecret(key, v, n.Value, w.src(n), true)
		return true
	}
	val, err := w.l.resolveRef(n.Value)
	if err != nil {
		w.fail(n, key, err)
		return false
	}
	*secretTarget(v) = NewSecret(val)
	return true
}

// joinKey appends a key segment to a dotted key.
func joinKey(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

// article prefixes a type name with "a" or "an".
func article(s string) string {
	if s != "" && strings.ContainsRune("aeiou", rune(s[0])) {
		return "an " + s
	}
	return "a " + s
}
