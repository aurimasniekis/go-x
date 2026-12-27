package markdown

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/aurimasniekis/go-x/telegram/bot"
)

// maxInboundEntities is the number of entities of one inbound message that are read; the rest are ignored.
const maxInboundEntities = 1000

// FromEntities converts an inbound Telegram text with entities (offsets in UTF-16 code units) into Markdown. Plain runs
// have their Markdown metacharacters escaped, so the text reads back as it was sent. Bold, italic, strikethrough,
// code, pre (with language), text links (allowlisted URLs only), URLs, e-mail addresses, mentions and block quotes
// keep their meaning; spoiler, underline and every other entity become plain text, and a custom emoji is its alt text
// (which is already the entity's text).
//
// Entities are untrusted: out-of-range, empty, overlapping and illegally nested entities are ignored, and offsets
// that fall inside a surrogate pair are widened to whole characters. It never panics.
func FromEntities(text string, entities []bot.MessageEntity) string {
	text = strings.ToValidUTF8(text, "�")
	u := utf16.Encode([]rune(text))
	// Parse drops control characters and reads the Unicode separators as line breaks. Left in, they could empty a code
	// span or start a line whose first character was not escaped.
	for i, c := range u {
		switch {
		case c == '\n' || c == '\t':
		case c < 0x20 || (c >= 0x7f && c < 0xa0):
			u[i] = ' '
		case c == 0x2028 || c == 0x2029:
			u[i] = '\n'
		}
	}
	w := &mdWriter{u: u, lineStart: true}
	root := &inode{end: len(u)}
	root.kids = tree(u, entities)
	w.node(root)
	return strings.TrimRight(w.out.String(), "\n")
}

type inode struct {
	e          bot.MessageEntity
	start, end int
	kids       []*inode
}

// inline entity kinds that can be part of others; leaf kinds contain nothing; block kinds start lines.
func entityClass(t string) (known, leaf, block bool) {
	switch t {
	case entBold, entItalic, entStrikethrough:
		return true, false, false
	case entTextLink:
		return true, false, false
	case entCode, "url", "email", "mention":
		return true, true, false
	case entPre:
		return true, true, true
	case entBlockquote, entExpandable:
		return true, false, true
	}
	return false, false, false
}

func isLinkish(t string) bool {
	switch t {
	case entTextLink, "url", "email", "mention", entCode, entPre:
		return true
	}
	return false
}

// tree validates the entities and nests them. Entities that partly overlap an earlier one, or that break Telegram's
// nesting rules, are dropped.
func tree(u []uint16, ents []bot.MessageEntity) []*inode {
	n := len(u)
	var nodes []*inode
	for i, e := range ents {
		if i >= maxInboundEntities {
			break
		}
		if known, _, _ := entityClass(e.Type); !known || e.Offset < 0 || e.Length <= 0 || e.Offset >= n {
			continue
		}
		start, end := e.Offset, e.Offset+min(e.Length, n-e.Offset)
		if start > 0 && utf16.IsSurrogate(rune(u[start])) && u[start] >= 0xdc00 {
			start--
		}
		if end < n && utf16.IsSurrogate(rune(u[end])) && u[end] >= 0xdc00 {
			end++
		}
		nodes = append(nodes, &inode{e: e, start: start, end: end})
	}
	slices.SortStableFunc(nodes, func(a, b *inode) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end), cmp.Compare(rank(a.e.Type), rank(b.e.Type)))
	})
	root := &inode{end: n}
	stack := []*inode{root}
	for _, nd := range nodes {
		for len(stack) > 1 && stack[len(stack)-1].end <= nd.start {
			stack = stack[:len(stack)-1]
		}
		top := stack[len(stack)-1]
		if nd.end > top.end || !canContain(stack, nd.e.Type) {
			continue
		}
		top.kids = append(top.kids, nd)
		stack = append(stack, nd)
	}
	return root.kids
}

// rank orders entities with the same range: blocks outside, links next, styles inside.
func rank(t string) int {
	switch t {
	case entBlockquote, entExpandable:
		return 0
	case entPre:
		return 1
	case entTextLink, "url", "email", "mention", entCode:
		return 2
	}
	return 3
}

// canContain reports whether an entity of type t may open inside the open entities of stack.
func canContain(stack []*inode, t string) bool {
	_, _, block := entityClass(t)
	for _, p := range stack[1:] {
		pt := p.e.Type
		if t == pt && rank(t) == 3 {
			// A style in itself changes nothing, and its delimiters would run together: "~~~~" can open a fence.
			return false
		}
		if _, leaf, _ := entityClass(pt); leaf {
			return false
		}
		if block && (rank(pt) >= 2 || pt == entBlockquote || pt == entExpandable) {
			// A quote or pre starts lines: not inside a link or style, and quotes don't nest.
			if t != entPre || (pt != entBlockquote && pt != entExpandable) {
				return false
			}
		}
		if isLinkish(t) && pt == entTextLink {
			return false
		}
	}
	return true
}

// mdWriter writes Markdown, tracking line starts (for escaping) and block quote prefixes.
type mdWriter struct {
	u   []uint16
	out bytes.Buffer
	// lineStart is set at the start of a line, after any quote prefix.
	lineStart bool
	// quote is set inside a block quote: every new line starts with "> ".
	quote bool
	// pending is the number of line breaks not yet written.
	pending int
	// afterBlock is set after a block (code fence, quote) ended, so the next break is a plain newline.
	afterBlock bool
	// inline counts open inline spans, inside which line breaks are hard breaks.
	inline int
	// line is the length of out where the current line starts, after any quote prefix; content is the same after leading
	// spaces.
	line, content int
}

func (w *mdWriter) startLine() {
	w.lineStart = true
	w.line = w.out.Len()
	w.content = w.line
}

func (w *mdWriter) newline() {
	w.out.WriteByte('\n')
	if w.quote {
		w.out.WriteString("> ")
	}
	w.startLine()
}

// flush writes the pending line breaks before content; block says the content starts a block.
func (w *mdWriter) flush(block bool) {
	n := w.pending
	w.pending = 0
	if w.out.Len() == 0 {
		w.afterBlock = false
		return
	}
	// Leading spaces are written as character references, so a line can have content while lineStart is still set.
	if n == 0 && (w.afterBlock && !w.lineStart || block && w.out.Len() > w.line) {
		n = 1
	}
	switch {
	case n == 0:
	case n >= 2 && w.inline == 0:
		w.newline()
		w.newline()
	case w.afterBlock || block:
		w.newline()
	default:
		w.out.WriteByte('\\')
		w.newline()
	}
	w.afterBlock = false
}

func (w *mdWriter) node(nd *inode) {
	pos := nd.start
	for i := 0; i < len(nd.kids); i++ {
		k := nd.kids[i]
		if k.e.Type == entCode {
			// Code spans side by side would join their backticks into runs that delimit something else: write one span.
			start := k.start
			for i+1 < len(nd.kids) && nd.kids[i+1].e.Type == entCode && nd.kids[i+1].start == k.end {
				i++
				k = nd.kids[i]
			}
			k = &inode{e: k.e, start: start, end: k.end}
		}
		w.plain(pos, k.start)
		w.entity(k)
		pos = k.end
	}
	w.plain(pos, nd.end)
}

// text returns the units [a, b) as a string.
func (w *mdWriter) text(a, b int) string { return utf16Decode(w.u[a:b]) }

// plain writes a plain run, escaping Markdown metacharacters.
func (w *mdWriter) plain(a, b int) {
	rs := []rune(w.text(a, b))
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if r == '\n' {
			w.pending++
			continue
		}
		w.flush(false)
		if w.lineStart {
			// Leading whitespace of four columns or a tab would start an indented code block.
			j := i
			for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
				j++
			}
			if j > i {
				ws := rs[i:j]
				// CommonMark strips leading whitespace (or makes code of it): keep it as character references.
				{
					for _, c := range ws {
						if c == '\t' {
							w.out.WriteString("&#9;")
						} else {
							w.out.WriteString("&#32;")
						}
					}
				}
				w.content = w.out.Len()
				i = j - 1
				continue
			}
			w.lineStart = false
			if strings.ContainsRune("#-+=", r) {
				w.out.WriteByte('\\')
			}
		}
		// The number of a list item can come from an earlier run than its delimiter, so look at what the line holds.
		if (r == '.' || r == ')') && isNumber(w.out.Bytes()[w.content:]) {
			w.out.WriteByte('\\')
		}
		if strings.ContainsRune("\\`*_[]<>~|&", r) {
			w.out.WriteByte('\\')
		}
		w.out.WriteRune(r)
	}
}

// isNumber reports whether s can be the number of an ordered list item.
func isNumber(s []byte) bool {
	return len(s) >= 1 && len(s) <= 9 && len(bytes.Trim(s, "0123456789")) == 0
}

func (w *mdWriter) entity(nd *inode) {
	switch t := nd.e.Type; t {
	case entBold:
		w.span("**", nd)
	case entItalic:
		w.span("*", nd)
	case entStrikethrough:
		w.span("~~", nd)
	case entCode:
		w.flush(false)
		w.lineStart = false
		w.out.WriteString(codeSpan(strings.ReplaceAll(w.text(nd.start, nd.end), "\n", " ")))
	case entPre:
		w.pre(nd)
	case entBlockquote, entExpandable:
		w.blockquote(nd)
	case entTextLink:
		u, ok := AllowedURL(nd.e.URL)
		if !ok {
			w.node(nd)
			return
		}
		w.link(nd, u)
	case "url":
		s := w.text(nd.start, nd.end)
		l := strings.ToLower(s)
		if u, ok := AllowedURL(s); ok && (strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")) {
			w.link(nd, u)
			return
		}
		w.node(nd)
	case "email":
		s := w.text(nd.start, nd.end)
		if u, ok := AllowedURL("mailto:" + s); ok {
			w.link(nd, u)
			return
		}
		w.node(nd)
	case "mention":
		s := w.text(nd.start, nd.end)
		if usernameRE.MatchString(s) {
			w.link(nd, "https://t.me/"+s[1:])
			return
		}
		w.node(nd)
	default:
		w.node(nd)
	}
}

// span writes an emphasis span. Leading and trailing whitespace goes outside the delimiters, where CommonMark needs
// it; a span of only whitespace is written plainly.
func (w *mdWriter) span(delim string, nd *inode) {
	s, e := nd.start, nd.end
	for s < e && isSpace(w.u[s]) {
		s++
	}
	for e > s && isSpace(w.u[e-1]) {
		e--
	}
	if s == e {
		w.plain(nd.start, nd.end)
		return
	}
	inner := &inode{start: s, end: e}
	for _, k := range nd.kids {
		if k.start >= s && k.end <= e {
			inner.kids = append(inner.kids, k)
		}
	}
	w.plain(nd.start, s)
	w.flush(false)
	w.lineStart = false
	w.out.WriteString(delim)
	w.inline++
	w.node(inner)
	w.inline--
	w.pending = min(w.pending, 1)
	w.flush(false)
	w.out.WriteString(delim)
	w.plain(e, nd.end)
}

func (w *mdWriter) link(nd *inode, u string) {
	w.flush(false)
	w.lineStart = false
	// "![" starts an image. A "!" written here is always a plain one without a backslash of its own.
	if b := w.out.Bytes(); bytes.HasSuffix(b, []byte("!")) {
		w.out.Truncate(len(b) - 1)
		w.out.WriteString(`\!`)
	}
	w.out.WriteByte('[')
	w.inline++
	w.node(nd)
	w.inline--
	w.pending = min(w.pending, 1)
	w.flush(false)
	r := strings.NewReplacer("<", "%3C", ">", "%3E", "\\", "%5C", "\n", "")
	w.out.WriteString("](<" + r.Replace(u) + ">)")
}

func (w *mdWriter) pre(nd *inode) {
	w.flush(true)
	if !w.lineStart {
		w.newline()
	}
	body := w.text(nd.start, nd.end)
	fence := strings.Repeat("`", max(3, longestRun(body, '`')+1))
	w.out.WriteString(fence + codeLanguage(nd.e.Language))
	for line := range strings.SplitSeq(body, "\n") {
		w.newline()
		w.out.WriteString(line)
	}
	w.newline()
	w.out.WriteString(fence)
	w.lineStart = false
	w.afterBlock = true
}

func (w *mdWriter) blockquote(nd *inode) {
	w.flush(true)
	if !w.lineStart {
		w.newline()
	}
	w.quote = true
	w.out.WriteString("> ")
	w.startLine()
	s, e := nd.start, nd.end
	for s < e && w.u[s] == '\n' {
		s++
	}
	inner := &inode{start: s, end: e}
	for _, k := range nd.kids {
		if k.start >= s {
			inner.kids = append(inner.kids, k)
		}
	}
	w.node(inner)
	w.pending = 0
	w.quote = false
	w.afterBlock = false
	w.pending = 2
}

// codeSpan wraps s in a backtick run longer than any inside it, padding with spaces where CommonMark would otherwise
// strip or join them.
func codeSpan(s string) string {
	fence := strings.Repeat("`", longestRun(s, '`')+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") ||
		(strings.HasPrefix(s, " ") && strings.HasSuffix(s, " ") && strings.Trim(s, " ") != "") {
		s = " " + s + " "
	}
	return fence + s + fence
}

func longestRun(s string, c byte) int {
	best, n := 0, 0
	for i := range len(s) {
		if s[i] == c {
			n++
			best = max(best, n)
		} else {
			n = 0
		}
	}
	return best
}
