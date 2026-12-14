package memory

import (
	"maps"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Note is one memory file. For Markdown files (".md") the known frontmatter
// keys are decoded into fields; other files have only Path, Name and Body.
//
// A Note keeps what it was parsed from: [Note.Marshal] writes unchanged
// frontmatter back byte for byte, re-renders only the known keys whose field
// changed, and preserves unknown keys, comments and their order.
//
// A Note is a plain value; it is not safe for concurrent modification.
type Note struct {
	// Path is the slash-separated path inside the collection, such as
	// "release/order.md".
	Path string
	// Name is the note's unique name (frontmatter "name"). It defaults to
	// the file name without extension.
	Name string
	// Description is a one-line summary used by the index (frontmatter
	// "description"). It defaults to the first heading or line of the body.
	Description string
	// Type is the kind of memory: user, feedback, project, reference,
	// insight or any other word (frontmatter "type").
	Type string
	// Tags are free-form labels (frontmatter "tags").
	Tags []string
	// Pinned notes are rendered in full by [Render] (frontmatter "pinned").
	Pinned bool
	// Expires is the date after which the note is stale; zero when unset
	// (frontmatter "expires", YYYY-MM-DD or RFC 3339).
	Expires time.Time
	// Conflict is set on a conflict sibling: the path of the note it
	// conflicts with (frontmatter "conflict"). For files without
	// frontmatter it is derived from a sibling's file name.
	Conflict string
	// Meta holds the free-form "metadata" map, one level of scalar values.
	Meta map[string]string
	// Links are the [[name]] links found in Body, in order, without
	// duplicates. Marshal ignores this field.
	Links []string
	// Body is everything after the frontmatter.
	Body string

	orig *noteOrig
}

type noteOrig struct {
	fm                       *frontmatter
	body                     string
	name, description, typ   string
	tags                     []string
	pinned                   bool
	expires                  time.Time
	conflict                 string
	meta                     map[string]string
	derivedName, derivedDesc string
}

// isMarkdown reports whether p names a Markdown note.
func isMarkdown(p string) bool { return strings.EqualFold(path.Ext(p), ".md") }

func stem(p string) string {
	b := path.Base(p)
	return strings.TrimSuffix(b, path.Ext(b))
}

// ParseNote parses data as the note at path p. Markdown frontmatter must be
// in the supported YAML subset (see the package documentation); otherwise
// ParseNote returns an error wrapping [ErrInvalidNote]. Data that is not
// UTF-8 returns an error wrapping [ErrInvalidContent]. Files without
// frontmatter, and files that are not Markdown, are always valid.
func ParseNote(p string, data []byte) (*Note, error) {
	if !utf8.Valid(data) {
		return nil, ErrInvalidContent
	}
	s := string(data)
	n := &Note{Path: p, Name: stem(p)}
	if !isMarkdown(p) {
		n.Body = s
		n.orig = &noteOrig{body: s, derivedName: n.Name}
		n.Conflict = siblingOf(p)
		return n, nil
	}
	fm, body, err := splitFrontmatter(s)
	if err != nil {
		return nil, err
	}
	n.Body = body
	o := &noteOrig{fm: fm, body: body, derivedName: n.Name, derivedDesc: firstLine(body)}
	n.Description = o.derivedDesc
	if fm != nil {
		if err := n.decode(fm); err != nil {
			return nil, err
		}
	}
	if n.Conflict == "" && (fm == nil || !hasKey(fm, "conflict")) {
		n.Conflict = siblingOf(p)
	}
	o.name, o.description, o.typ = n.Name, n.Description, n.Type
	o.tags = slices.Clone(n.Tags)
	o.pinned, o.expires, o.conflict = n.Pinned, n.Expires, n.Conflict
	o.meta = maps.Clone(n.Meta)
	n.orig = o
	n.Links = parseLinks(body)
	return n, nil
}

func hasKey(fm *frontmatter, k string) bool {
	_, ok := fm.get(k)
	return ok
}

func (n *Note) decode(fm *frontmatter) error {
	for i := range fm.entries {
		e := &fm.entries[i]
		v := e.val
		switch e.key {
		case "name", "description", "type", "conflict":
			if v.kind != fmScalar && v.kind != fmNull {
				return noteErr("frontmatter key %q: want a single value", e.key)
			}
			switch e.key {
			case "name":
				if v.s != "" {
					n.Name = v.s
				}
			case "description":
				n.Description = v.s
			case "type":
				n.Type = v.s
			default:
				n.Conflict = v.s
			}
		case "tags":
			switch v.kind {
			case fmList:
				n.Tags = slices.Clone(v.list)
			case fmScalar:
				n.Tags = []string{v.s}
			case fmMap:
				return noteErr("frontmatter key \"tags\": want a list")
			case fmNull:
			}
		case "pinned":
			if v.kind == fmNull {
				continue
			}
			switch strings.ToLower(v.s) {
			case "true":
				n.Pinned = true
			case "false":
			default:
				return noteErr("frontmatter key \"pinned\": want true or false")
			}
		case "expires":
			if v.kind == fmNull || v.s == "" {
				continue
			}
			t, err := parseDate(v.s)
			if err != nil {
				return noteErr("frontmatter key \"expires\": want YYYY-MM-DD or RFC 3339")
			}
			n.Expires = t
		case "metadata":
			switch v.kind {
			case fmMap:
				n.Meta = make(map[string]string, len(v.m))
				for _, p := range v.m {
					n.Meta[p.k] = p.v
				}
			case fmNull:
			case fmScalar, fmList:
				return noteErr("frontmatter key \"metadata\": want a map")
			}
		}
	}
	return nil
}

func parseDate(s string) (time.Time, error) {
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, err //nolint:wrapcheck // replaced by the caller
	}
	return t, nil
}

func formatDate(t time.Time) string {
	if t.Equal(t.Truncate(24*time.Hour)) && t.Location() == time.UTC {
		return t.Format(time.DateOnly)
	}
	return t.Format(time.RFC3339)
}

// firstLine returns the first heading or non-empty line of body, without
// heading marks, cut to 200 bytes on a rune boundary.
func firstLine(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		t := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if t == "" {
			continue
		}
		if len(t) > 200 {
			cut := 200
			for cut > 0 && !utf8.RuneStart(t[cut]) {
				cut--
			}
			t = t[:cut]
		}
		return t
	}
	return ""
}

// parseLinks returns the [[name]] links in body.
func parseLinks(body string) []string {
	var out []string
	rest := body
	for {
		i := strings.Index(rest, "[[")
		if i < 0 {
			return out
		}
		rest = rest[i+2:]
		j := strings.Index(rest, "]]")
		if j < 0 {
			return out
		}
		name := strings.TrimSpace(rest[:j])
		if name != "" && !strings.ContainsAny(name, "\n[]") && !slices.Contains(out, name) {
			out = append(out, name)
		}
		rest = rest[j+2:]
	}
}

// siblingOf returns the path a conflict sibling's file name points at
// ("a/b~ses.md" → "a/b.md"), or "" when p is not a sibling name.
func siblingOf(p string) string {
	dir, file := path.Split(p)
	ext := path.Ext(file)
	st := strings.TrimSuffix(file, ext)
	i := strings.LastIndexByte(st, '~')
	if i <= 0 || i == len(st)-1 {
		return ""
	}
	return dir + st[:i] + ext
}

// Marshal returns the note's file content. An unchanged parsed note returns
// exactly the bytes it was parsed from. Files that are not Markdown are their
// Body.
func (n *Note) Marshal() []byte {
	if !isMarkdown(n.Path) {
		return []byte(n.Body)
	}
	o := n.orig
	if o == nil {
		o = &noteOrig{derivedName: stem(n.Path), derivedDesc: firstLine(n.Body)}
		o.name, o.description = o.derivedName, o.derivedDesc
	}
	changed := n.changedKeys(o)
	if o.fm != nil && len(changed) == 0 && n.Body == o.body {
		return []byte(o.fm.block + o.body)
	}
	var b strings.Builder
	present := map[string]bool{}
	if o.fm != nil {
		for i := range o.fm.entries {
			e := &o.fm.entries[i]
			present[e.key] = true
			if !changed[e.key] {
				b.WriteString(e.lead + e.raw)
				continue
			}
			b.WriteString(e.lead)
			if v, ok := n.value(e.key, o); ok {
				b.WriteString(renderEntry(e.key, v))
			}
		}
	}
	for _, k := range knownKeys() {
		if present[k] {
			continue
		}
		if v, ok := n.value(k, o); ok && (changed[k] || o.fm == nil) {
			b.WriteString(renderEntry(k, v))
		}
	}
	if o.fm == nil && b.Len() == 0 {
		return []byte(n.Body)
	}
	trailer := ""
	if o.fm != nil {
		trailer = o.fm.trailer
	}
	return []byte("---\n" + b.String() + trailer + "---\n" + n.Body)
}

func knownKeys() []string {
	return []string{"name", "description", "type", "tags", "pinned", "expires", "conflict", "metadata"}
}

// value returns the frontmatter value for a known key, and false when the key
// should not be written.
func (n *Note) value(k string, o *noteOrig) (fmValue, bool) {
	scalar := func(s string) (fmValue, bool) { return fmValue{kind: fmScalar, s: s}, s != "" }
	switch k {
	case "name":
		if n.Name == o.derivedName && (o.fm == nil || !hasKey(o.fm, "name")) {
			return fmValue{}, false
		}
		return scalar(n.Name)
	case "description":
		if n.Description == o.derivedDesc && (o.fm == nil || !hasKey(o.fm, "description")) {
			return fmValue{}, false
		}
		return scalar(n.Description)
	case "type":
		return scalar(n.Type)
	case "conflict":
		return scalar(n.Conflict)
	case "tags":
		return fmValue{kind: fmList, list: n.Tags}, len(n.Tags) > 0
	case "pinned":
		return fmValue{kind: fmScalar, s: "true"}, n.Pinned
	case "expires":
		return fmValue{kind: fmScalar, s: formatDate(n.Expires)}, !n.Expires.IsZero()
	case "metadata":
		keys := slices.Sorted(maps.Keys(n.Meta))
		v := fmValue{kind: fmMap}
		for _, mk := range keys {
			v.m = append(v.m, fmPair{mk, n.Meta[mk]})
		}
		return v, len(keys) > 0
	}
	return fmValue{}, false
}

func (n *Note) changedKeys(o *noteOrig) map[string]bool {
	c := map[string]bool{}
	c["name"] = n.Name != o.name
	c["description"] = n.Description != o.description
	c["type"] = n.Type != o.typ
	c["tags"] = !slices.Equal(n.Tags, o.tags)
	c["pinned"] = n.Pinned != o.pinned
	c["expires"] = !n.Expires.Equal(o.expires)
	c["conflict"] = n.Conflict != o.conflict
	c["metadata"] = !maps.Equal(n.Meta, o.meta)
	for k, v := range c {
		if !v {
			delete(c, k)
		}
	}
	return c
}
