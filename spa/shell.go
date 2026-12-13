package spa

import "bytes"

// shell is index.html split at the places where the nonce goes.
type shell struct {
	doc   []byte   // the original document
	parts [][]byte // the document between insertion points
	kinds []byte   // what goes between parts[i] and parts[i+1]
	meta  string   // the nonce meta tag's name
}

const (
	insertAttr byte = iota // ` nonce="…"` after a tag name
	insertMeta             // <meta name="…" content="…">
)

// parseShell finds where nonces go in doc: after the name of every script,
// style and link start tag, and, when meta is not empty, a meta tag at the
// start of the head (or before the first such tag without a head tag). It
// skips comments and the text of the raw text elements script, style,
// textarea, title, xmp, iframe, noembed and noframes (and everything after
// plaintext), so markup inside them is not touched. noscript content is
// parsed as markup.
func parseShell(doc []byte, meta string) *shell {
	type point struct {
		at   int
		kind byte
	}
	var points []point
	lower := asciiLower(doc)
	metaAt, firstTag := -1, -1
	for i := 0; i < len(doc); {
		lt := bytes.IndexByte(doc[i:], '<')
		if lt < 0 {
			break
		}
		start := i + lt
		if bytes.HasPrefix(doc[start:], []byte("<!--")) {
			// "<!-->" and "<!--->" are complete, empty comments.
			switch {
			case bytes.HasPrefix(doc[start+4:], []byte(">")):
				i = start + 5
				continue
			case bytes.HasPrefix(doc[start+4:], []byte("->")):
				i = start + 6
				continue
			}
			end := bytes.Index(doc[start+4:], []byte("-->"))
			if end < 0 {
				break
			}
			i = start + 4 + end + 3
			continue
		}
		nameEnd := start + 1
		for nameEnd < len(doc) && isTagNameByte(doc[nameEnd]) {
			nameEnd++
		}
		if nameEnd == start+1 || !isLetter(doc[start+1]) || nameEnd == len(doc) {
			i = start + 1
			continue
		}
		name := string(lower[start+1 : nameEnd])
		tagEnd := endOfTag(doc, nameEnd)
		switch name {
		case "script", "style", "link":
			if firstTag < 0 {
				firstTag = start
			}
			points = append(points, point{nameEnd, insertAttr})
		case "head":
			if metaAt < 0 {
				metaAt = tagEnd
			}
		}
		i = tagEnd
		switch name {
		case "script", "style", "title", "textarea", "xmp", "iframe", "noembed", "noframes":
			i = rawTextEnd(lower, i, name)
		case "plaintext":
			i = len(doc)
		}
	}
	if meta != "" {
		if metaAt < 0 {
			metaAt = firstTag
		}
		if metaAt < 0 {
			metaAt = len(doc)
		}
		// Keep the points in document order: the meta goes before any attribute
		// at the same offset (none can be, as both follow a tag boundary).
		at := 0
		for at < len(points) && points[at].at < metaAt {
			at++
		}
		points = append(points, point{})
		copy(points[at+1:], points[at:])
		points[at] = point{metaAt, insertMeta}
	}
	s := &shell{doc: doc, meta: meta}
	prev := 0
	for _, p := range points {
		s.parts = append(s.parts, doc[prev:p.at])
		s.kinds = append(s.kinds, p.kind)
		prev = p.at
	}
	s.parts = append(s.parts, doc[prev:])
	return s
}

// render returns the document with nonce inserted; nonce must be valid.
func (s *shell) render(nonce string) []byte {
	attr := ` nonce="` + nonce + `"`
	meta := `<meta name="` + s.meta + `" content="` + nonce + `">`
	out := make([]byte, 0, len(s.doc)+len(s.kinds)*len(meta))
	for i, part := range s.parts {
		out = append(out, part...)
		if i < len(s.kinds) {
			if s.kinds[i] == insertMeta {
				out = append(out, meta...)
			} else {
				out = append(out, attr...)
			}
		}
	}
	return out
}

// rawTextEnd returns the offset of the end tag that closes the raw text
// element name whose content starts at i, or len(lower). An end tag is
// "</name" followed by whitespace, '/', '>' or the end of the document.
func rawTextEnd(lower []byte, i int, name string) int {
	closer := []byte("</" + name)
	for i < len(lower) {
		at := bytes.Index(lower[i:], closer)
		if at < 0 {
			break
		}
		i += at
		next := i + len(closer)
		if next == len(lower) || isSpace(lower[next]) || lower[next] == '/' || lower[next] == '>' {
			return i
		}
		i = next
	}
	return len(lower)
}

// endOfTag returns the offset just past the '>' that ends the tag whose
// attributes start at i, skipping quoted attribute values, or len(doc).
func endOfTag(doc []byte, i int) int {
	for i < len(doc) {
		switch doc[i] {
		case '>':
			return i + 1
		case '=':
			i++
			for i < len(doc) && isSpace(doc[i]) {
				i++
			}
			if i < len(doc) && (doc[i] == '"' || doc[i] == '\'') {
				q := doc[i]
				end := bytes.IndexByte(doc[i+1:], q)
				if end < 0 {
					return len(doc)
				}
				i += end + 2
			}
		default:
			i++
		}
	}
	return len(doc)
}

func asciiLower(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return out
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isTagNameByte(c byte) bool { return isLetter(c) || c >= '0' && c <= '9' || c == '-' }

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
