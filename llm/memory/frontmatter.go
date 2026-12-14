package memory

import (
	"fmt"
	"strconv"
	"strings"
)

// The frontmatter of a note is a strict YAML subset:
//
//   - top-level "key: value" lines, keys of letters, digits, '_', '-' and '.';
//   - scalars: plain, "double quoted" (escapes \\ \" \n \t \r \/ \xHH) or
//     'single quoted' ('' for a quote), with "# comments" after them;
//   - flow lists of scalars ([a, "b"]) and block lists ("- item" lines);
//   - one nesting level of maps: flow ({k: v}) or block ("  k: v" lines)
//     whose values are scalars;
//   - blank and comment lines anywhere.
//
// Anchors, tags, block scalars (| and >), multi-line scalars and deeper
// nesting are refused with ErrInvalidNote.

type fmKind int

const (
	fmNull fmKind = iota
	fmScalar
	fmList
	fmMap
)

type fmPair struct{ k, v string }

type fmValue struct {
	kind fmKind
	s    string
	list []string
	m    []fmPair
}

type fmEntry struct {
	key  string
	lead string // blank and comment lines before the entry
	raw  string // the entry's own lines
	val  fmValue
}

type frontmatter struct {
	entries []fmEntry
	trailer string // blank and comment lines after the last entry
	block   string // the whole block, from the opening to the closing line
}

func (f *frontmatter) get(key string) (fmValue, bool) {
	for i := range f.entries {
		if f.entries[i].key == key {
			return f.entries[i].val, true
		}
	}
	return fmValue{}, false
}

// syntaxError describes a frontmatter syntax problem; noteErr wraps it with
// ErrInvalidNote.
type syntaxError string

func (e syntaxError) Error() string { return string(e) }

func syntaxErr(format string, args ...any) error { return syntaxError(fmt.Sprintf(format, args...)) }

func noteErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidNote, fmt.Sprintf(format, args...))
}

// splitFrontmatter splits data into its frontmatter (nil when there is none)
// and body.
func splitFrontmatter(data string) (*frontmatter, string, error) {
	first, rest, ok := strings.Cut(data, "\n")
	if !ok || strings.TrimSuffix(first, "\r") != "---" {
		return nil, data, nil
	}
	var inner []string
	pos := len(first) + 1
	closed := false
	for rest != "" {
		line, after, found := strings.Cut(rest, "\n")
		full := line
		if found {
			full += "\n"
		}
		pos += len(full)
		rest = after
		if strings.TrimSuffix(line, "\r") == "---" {
			closed = true
			break
		}
		inner = append(inner, full)
	}
	if !closed {
		return nil, "", noteErr("unterminated frontmatter")
	}
	fm, err := parseFrontmatter(inner)
	if err != nil {
		return nil, "", err
	}
	fm.block = data[:pos]
	return fm, data[pos:], nil
}

func lineText(l string) string { return strings.TrimRight(l, "\r\n") }

func isBlankOrComment(l string) bool {
	t := strings.TrimSpace(lineText(l))
	return t == "" || strings.HasPrefix(t, "#")
}

func isIndented(l string) bool { return l != "" && (l[0] == ' ' || l[0] == '\t') }

func validKey(k string) bool {
	if k == "" || len(k) > 128 {
		return false
	}
	for i := range len(k) {
		c := k[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_':
		case (c == '-' || c == '.') && i > 0:
		default:
			return false
		}
	}
	return true
}

func parseFrontmatter(lines []string) (*frontmatter, error) {
	fm := &frontmatter{}
	seen := map[string]bool{}
	var lead strings.Builder
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if isBlankOrComment(l) {
			lead.WriteString(l)
			continue
		}
		if isIndented(l) {
			return nil, noteErr("frontmatter line %d: unexpected indentation", i+2)
		}
		key, rest, ok := strings.Cut(lineText(l), ":")
		if !ok || !validKey(key) || (rest != "" && rest[0] != ' ' && rest[0] != '\t') {
			return nil, noteErr("frontmatter line %d: want \"key: value\"", i+2)
		}
		if seen[key] {
			return nil, noteErr("frontmatter key %q repeated", key)
		}
		seen[key] = true
		e := fmEntry{key: key, lead: lead.String(), raw: l}
		lead.Reset()
		rest = strings.TrimSpace(rest)
		if rest == "" || strings.HasPrefix(rest, "#") {
			j := i + 1
			for j < len(lines) && isIndented(lines[j]) {
				j++
			}
			v, err := parseBlock(key, lines[i+1:j])
			if err != nil {
				return nil, err
			}
			for _, b := range lines[i+1 : j] {
				e.raw += b
			}
			e.val = v
			i = j - 1
		} else {
			v, err := parseInline(rest, true)
			if err != nil {
				return nil, noteErr("frontmatter key %q: %v", key, err)
			}
			e.val = v
		}
		fm.entries = append(fm.entries, e)
	}
	fm.trailer = lead.String()
	return fm, nil
}

func parseBlock(key string, lines []string) (fmValue, error) {
	var items []string
	var pairs []fmPair
	indent := ""
	for _, l := range lines {
		if isBlankOrComment(l) {
			continue
		}
		if strings.HasPrefix(l, "\t") || strings.Contains(leadingSpace(l), "\t") {
			return fmValue{}, noteErr("frontmatter key %q: tab indentation", key)
		}
		switch ls := leadingSpace(l); {
		case indent == "":
			indent = ls
		case ls != indent:
			return fmValue{}, noteErr("frontmatter key %q: inconsistent indentation (deeper nesting is not supported)", key)
		}
		t := strings.TrimSpace(lineText(l))
		if t == "-" || strings.HasPrefix(t, "- ") {
			if pairs != nil {
				return fmValue{}, noteErr("frontmatter key %q: mixed list and map", key)
			}
			s, err := parseScalar(strings.TrimSpace(t[1:]), true)
			if err != nil {
				return fmValue{}, noteErr("frontmatter key %q: %v", key, err)
			}
			items = append(items, s)
			continue
		}
		if items != nil {
			return fmValue{}, noteErr("frontmatter key %q: mixed list and map", key)
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok || !validKey(k) || (v != "" && v[0] != ' ') {
			return fmValue{}, noteErr("frontmatter key %q: want \"- item\" or \"key: value\" lines", key)
		}
		s, err := parseScalar(strings.TrimSpace(v), true)
		if err != nil {
			return fmValue{}, noteErr("frontmatter key %q.%s: %v", key, k, err)
		}
		for _, p := range pairs {
			if p.k == k {
				return fmValue{}, noteErr("frontmatter key %q.%s repeated", key, k)
			}
		}
		pairs = append(pairs, fmPair{k, s})
	}
	switch {
	case items != nil:
		return fmValue{kind: fmList, list: items}, nil
	case pairs != nil:
		return fmValue{kind: fmMap, m: pairs}, nil
	}
	return fmValue{kind: fmNull}, nil
}

func leadingSpace(l string) string {
	return l[:len(l)-len(strings.TrimLeft(l, " \t"))]
}

// parseInline parses a value written on the key's line.
func parseInline(s string, top bool) (fmValue, error) {
	switch s[0] {
	case '[':
		items, err := splitFlow(s, '[', ']')
		if err != nil {
			return fmValue{}, err
		}
		list := make([]string, 0, len(items))
		for _, it := range items {
			v, err := parseScalar(it, false)
			if err != nil {
				return fmValue{}, err
			}
			list = append(list, v)
		}
		return fmValue{kind: fmList, list: list}, nil
	case '{':
		items, err := splitFlow(s, '{', '}')
		if err != nil {
			return fmValue{}, err
		}
		pairs := make([]fmPair, 0, len(items))
		for _, it := range items {
			k, v, ok := strings.Cut(it, ":")
			k = strings.TrimSpace(k)
			if !ok || !validKey(k) {
				return fmValue{}, syntaxErr("flow map item: want key: value")
			}
			val, err := parseScalar(strings.TrimSpace(v), false)
			if err != nil {
				return fmValue{}, err
			}
			for _, p := range pairs {
				if p.k == k {
					return fmValue{}, syntaxErr("flow map key %q repeated", k)
				}
			}
			pairs = append(pairs, fmPair{k, val})
		}
		return fmValue{kind: fmMap, m: pairs}, nil
	}
	v, err := parseScalar(s, top)
	if err != nil {
		return fmValue{}, err
	}
	return fmValue{kind: fmScalar, s: v}, nil
}

// splitFlow splits "[a, b]" (or "{...}") into its trimmed items, honoring
// quotes. Text after the closing bracket must be a comment.
func splitFlow(s string, open, closeCh byte) ([]string, error) {
	var items []string
	start := 1
	quote := byte(0)
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '"':
			switch c {
			case '\\':
				i++
			case '"':
				quote = 0
			}
		case quote == '\'':
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					quote = 0
				}
			}
		case (c == '"' || c == '\'') && strings.TrimSpace(s[start:i]) == "":
			quote = c
		case c == open || c == '[' || c == '{':
			return nil, syntaxErr("nested collections are not supported")
		case c == ',' || c == closeCh:
			it := strings.TrimSpace(s[start:i])
			if it == "" {
				if c == closeCh && len(items) == 0 {
					return checkTail(s[i+1:], items)
				}
				return nil, syntaxErr("empty item")
			}
			items = append(items, it)
			start = i + 1
			if c == closeCh {
				return checkTail(s[i+1:], items)
			}
		}
	}
	return nil, syntaxErr("unterminated %c", open)
}

func checkTail(rest string, items []string) ([]string, error) {
	rest = strings.TrimSpace(rest)
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return nil, syntaxErr("text after the closing bracket")
	}
	if items == nil {
		items = []string{}
	}
	return items, nil
}

func parseScalar(s string, top bool) (string, error) {
	if s == "" {
		return "", nil
	}
	switch s[0] {
	case '"':
		return parseDoubleQuoted(s)
	case '\'':
		end := -1
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				end = i
				break
			}
			b.WriteByte(s[i])
		}
		if end < 0 {
			return "", syntaxErr("unterminated quote")
		}
		if err := commentOnly(s[end+1:]); err != nil {
			return "", err
		}
		return b.String(), nil
	case '[', '{', ']', '}', '&', '*', '!', '|', '>', '%', '@', '`', ',':
		return "", syntaxErr("unsupported YAML syntax %q", s[0])
	case '#':
		return "", nil
	}
	if (s[0] == '-' || s[0] == '?' || s[0] == ':') && (len(s) == 1 || s[1] == ' ') {
		return "", syntaxErr("unsupported YAML syntax %q", s[0])
	}
	if i := strings.Index(s, " #"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, "\t#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if strings.Contains(s, ": ") || strings.HasSuffix(s, ":") {
		return "", syntaxErr("plain value contains \": \"; quote it")
	}
	if !top && strings.ContainsAny(s, "[]{}") {
		return "", syntaxErr("plain list item contains a bracket; quote it")
	}
	return s, nil
}

func commentOnly(rest string) error {
	rest = strings.TrimSpace(rest)
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return syntaxErr("text after the closing quote")
	}
	return nil
}

func parseDoubleQuoted(s string) (string, error) {
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			if err := commentOnly(s[i+1:]); err != nil {
				return "", err
			}
			return b.String(), nil
		case '\\':
			if i+1 >= len(s) {
				return "", syntaxErr("unterminated escape")
			}
			i++
			switch s[i] {
			case '\\', '"', '/':
				b.WriteByte(s[i])
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'x':
				if i+2 >= len(s) {
					return "", syntaxErr("short \\x escape")
				}
				n, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
				if err != nil {
					return "", syntaxErr("bad \\x escape")
				}
				b.WriteByte(byte(n))
				i += 2
			default:
				return "", syntaxErr("unsupported escape \\%c", s[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", syntaxErr("unterminated quote")
}

// renderScalar writes s as a plain scalar when that reads back unchanged, and
// double-quoted otherwise. item says whether it is a flow list or map item.
func renderScalar(s string, item bool) string {
	if plainSafe(s, item) {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(s) {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\n':
			b.WriteString("\\n")
		case c == '\t':
			b.WriteString("\\t")
		case c == '\r':
			b.WriteString("\\r")
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func plainSafe(s string, item bool) bool {
	if s == "" || s != strings.TrimSpace(s) {
		return false
	}
	if strings.ContainsAny(s[:1], "-?:,[]{}#&*!|>'\"%@`") {
		return false
	}
	if strings.Contains(s, ": ") || strings.Contains(s, " #") || strings.HasSuffix(s, ":") {
		return false
	}
	if item && strings.ContainsAny(s, ",[]{}") {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	switch strings.ToLower(s) {
	case "true", "false", "null", "yes", "no", "on", "off", "~":
		return false
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return false
	}
	return true
}

func renderList(items []string) string {
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = renderScalar(it, true)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func renderEntry(key string, v fmValue) string {
	switch v.kind {
	case fmScalar:
		return key + ": " + renderScalar(v.s, false) + "\n"
	case fmList:
		return key + ": " + renderList(v.list) + "\n"
	case fmMap:
		var b strings.Builder
		b.WriteString(key + ":\n")
		for _, p := range v.m {
			b.WriteString("  " + p.k + ": " + renderScalar(p.v, false) + "\n")
		}
		return b.String()
	case fmNull:
	}
	return key + ":\n"
}
