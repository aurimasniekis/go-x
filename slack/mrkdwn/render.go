package mrkdwn

import (
	"strconv"
	"strings"
	"unicode/utf8"

	gast "github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"
)

const (
	fence = "```"
	// ellipsis ends a body that was longer than MaxSource.
	ellipsis = "…"
	ruleLine = "———"
	// maxColumn is the widest a table column is padded to.
	maxColumn = 40
	// maxTargets bounds the bytes of link targets in one result: a link reference definition lets a few bytes of
	// source repeat a long URL any number of times. Later links are shown as their text.
	maxTargets = 4 * MaxSource
)

// zeroWidthSpace separates backticks that would otherwise open or close a Slack code block.
const zeroWidthSpace = string(rune(0x200b))

// FromMarkdown converts Markdown (CommonMark, the GFM extensions and
// footnotes) to Slack mrkdwn. It never fails or panics: any input gives a
// result, which is "" when there is nothing to show.
//
// Bold, italic, strikethrough, inline code, fenced and indented code, links,
// lists (with task boxes), block quotes and tables keep their meaning, and
// headings become bold lines. Tables become aligned text in a code block.
// Slack cannot nest quotes or show inline images: a nested quote is shown as
// one quote, and an image as its alt text after "🖼", linked when its URL is
// allowed. Code blocks are not quoted or indented. Raw HTML is shown as
// written.
//
// Only absolute http and https URLs with a host and no user info, and mailto
// URLs, up to 2048 bytes, become links; anything else is shown as the link's
// text, as are links beyond 512 KiB of targets in one result. "<", ">", "|",
// spaces and control characters in a URL are percent-encoded. Every "<", ">"
// and "&" of the input is escaped, so the only "<" in the result starts a link
// and no mention, special mention or date can come from the input.
//
// Slack has no escape for its formatting characters, so literal "*", "_" and
// "~" can still format text, and Slack shows a style only when its delimiters
// are at word boundaries. Where text would open or close a code block by
// accident, a zero-width space splits the backticks.
//
// The work is bounded: a body is cut at [MaxSource] bytes (the result then
// ends with "…"), and extreme nesting, delimiter counts and tables are shown
// flatter or as ordinary text.
func FromMarkdown(md string) string {
	src, cut := clean(md)
	b := []byte(src)
	r := renderer{src: b, dests: map[string]destination{}}
	lines := r.blocks(parse(b), 0, true)
	if cut {
		if len(lines) > 0 {
			lines = append(lines, line{})
		}
		lines = append(lines, line{s: ellipsis})
	}
	var out strings.Builder
	for i, l := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		switch {
		case !l.quoted:
			out.WriteString(l.s)
		case l.s == "":
			out.WriteByte('>')
		default:
			out.WriteString("> ")
			out.WriteString(l.s)
		}
	}
	return out.String()
}

// line is one line of output. Code lines (a fence or its content) are neither quoted nor indented.
type line struct {
	s            string
	code, quoted bool
}

type renderer struct {
	src []byte
	// targets is the number of bytes of link targets written so far.
	targets int
	dests   map[string]destination
}

// destination is a link destination as written in the source, resolved once: a reference definition gives every link
// that names it the same one.
type destination struct {
	// text is the destination, "" when it is longer than maxURL.
	text string
	// url is what to link to, "" when it is not allowed.
	url string
}

func (r *renderer) dest(raw []byte) destination {
	d, ok := r.dests[string(raw)]
	if !ok {
		if s := unescape(raw); len(s) <= maxURL {
			d.text = s
		}
		d.url, _ = allowedURL(d.text)
		r.dests[string(raw)] = d
	}
	return d
}

// spend takes n bytes from the budget of link targets, and reports whether they were there.
func (r *renderer) spend(n int) bool {
	if r.targets+n > maxTargets {
		return false
	}
	r.targets += n
	return true
}

// link reports whether u, a result of allowedURL, may be linked to.
func (r *renderer) link(u string) bool { return u != "" && r.spend(len(u)) }

// style is the inline context: the styles already open, and whether links or markers may be written.
type style struct {
	bold, italic, strike bool
	// link is set inside a link label, where no other link may start.
	link bool
	// plain is set in table cells, which are shown in a code block.
	plain bool
	depth int
}

// blocks renders the block children of n, separated by a blank line when spaced is set. depth is the number of
// quotes and lists above them.
func (r *renderer) blocks(n gast.Node, depth int, spaced bool) []line {
	var out []line
	for ch := n.FirstChild(); ch != nil; ch = ch.NextSibling() {
		ls := r.block(ch, depth)
		if len(ls) == 0 {
			continue
		}
		if spaced && len(out) > 0 {
			out = append(out, line{})
		}
		out = append(out, ls...)
	}
	return out
}

func (r *renderer) block(n gast.Node, depth int) []line {
	switch n := n.(type) {
	case *gast.Paragraph, *gast.TextBlock:
		return textLines(r.inlines(n, style{}))
	case *gast.Heading:
		return textLines(wrap(r.inlines(n, style{bold: true}), "*"))
	case *gast.ThematicBreak:
		return []line{{s: ruleLine}}
	case *gast.FencedCodeBlock:
		return codeLines(r.lines(n))
	case *gast.CodeBlock:
		return codeLines(r.lines(n))
	case *gast.Blockquote:
		out := r.blocks(n, depth+1, true)
		if depth < maxDepth {
			for i := range out {
				// A blank line next to a code block would be an empty quote of its own.
				edge := out[i].s == "" && (i > 0 && out[i-1].code || i+1 < len(out) && out[i+1].code)
				out[i].quoted = !out[i].code && !edge
			}
		}
		return out
	case *gast.List:
		return r.list(n, depth)
	case *east.Table:
		return r.table(n)
	case *east.FootnoteList:
		return r.footnotes(n, depth)
	}
	return r.blocks(n, depth, true)
}

func textLines(s string) []line {
	s = strings.Trim(breakFences(s), "\n")
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []line
	for l := range strings.SplitSeq(s, "\n") {
		out = append(out, line{s: l})
	}
	return out
}

// codeLines wraps code in fences.
func codeLines(code string) []line {
	code = strings.TrimRight(code, "\n")
	if code == "" {
		return nil
	}
	out := []line{{s: fence, code: true}}
	for l := range strings.SplitSeq(breakFences(escape(code)), "\n") {
		out = append(out, line{s: l, code: true})
	}
	return append(out, line{s: fence, code: true})
}

// lines returns the source lines of a block.
func (r *renderer) lines(n gast.Node) string {
	var b strings.Builder
	l := n.Lines()
	for i := range l.Len() {
		seg := l.At(i)
		b.Write(seg.Value(r.src))
	}
	return b.String()
}

func (r *renderer) list(n *gast.List, depth int) []line {
	var out []line
	num := max(n.Start, 0)
	for it := n.FirstChild(); it != nil; it = it.NextSibling() {
		mark := "• "
		if n.IsOrdered() {
			mark = strconv.Itoa(num) + ". "
			num++
		}
		if fc := it.FirstChild(); fc != nil {
			if cb, ok := fc.FirstChild().(*east.TaskCheckBox); ok {
				if cb.IsChecked {
					mark += "☑ "
				} else {
					mark += "☐ "
				}
			}
		}
		ls := r.blocks(it, depth+1, !n.IsTight)
		if len(ls) == 0 || ls[0].code {
			ls = append([]line{{s: strings.TrimRight(mark, " ")}}, ls...)
		} else {
			ls[0].s = mark + strings.TrimLeft(ls[0].s, " \t")
		}
		if depth < maxDepth {
			for i := 1; i < len(ls); i++ {
				if !ls[i].code && ls[i].s != "" {
					ls[i].s = "    " + ls[i].s
				}
			}
		}
		if !n.IsTight && len(out) > 0 {
			out = append(out, line{})
		}
		out = append(out, ls...)
	}
	return out
}

// table renders a table as aligned text in a code block: Slack has no tables.
func (r *renderer) table(n *east.Table) []line {
	var rows [][]string
	var widths []int
	for row := n.FirstChild(); row != nil; row = row.NextSibling() {
		var cells []string
		for c := row.FirstChild(); c != nil; c = c.NextSibling() {
			s := strings.ReplaceAll(r.inlines(c, style{plain: true}), "\n", " ")
			if len(cells) == len(widths) {
				widths = append(widths, 0)
			}
			widths[len(cells)] = max(widths[len(cells)], min(shownLen(s), maxColumn))
			cells = append(cells, s)
		}
		rows = append(rows, cells)
	}
	var b strings.Builder
	writeRow := func(cells []string) {
		var row strings.Builder
		for i, c := range cells {
			if i > 0 {
				row.WriteString(" | ")
			}
			row.WriteString(c)
			row.WriteString(strings.Repeat(" ", max(widths[i]-shownLen(c), 0)))
		}
		b.WriteString(strings.TrimRight(row.String(), " "))
		b.WriteByte('\n')
	}
	for i, cells := range rows {
		writeRow(cells)
		if i == 0 {
			rule := make([]string, len(widths))
			for j, w := range widths {
				rule[j] = strings.Repeat("-", max(w, 1))
			}
			writeRow(rule)
		}
	}
	// The cells are escaped already.
	out := []line{{s: fence, code: true}}
	for l := range strings.SplitSeq(breakFences(strings.TrimRight(b.String(), "\n")), "\n") {
		out = append(out, line{s: l, code: true})
	}
	return append(out, line{s: fence, code: true})
}

// shownLen is the number of characters Slack shows for escaped text.
func shownLen(s string) int {
	n := utf8.RuneCountInString(s)
	return n - 4*strings.Count(s, "&amp;") - 3*(strings.Count(s, "&lt;")+strings.Count(s, "&gt;"))
}

func (r *renderer) footnotes(n *east.FootnoteList, depth int) []line {
	var out []line
	for fn := n.FirstChild(); fn != nil; fn = fn.NextSibling() {
		f, ok := fn.(*east.Footnote)
		if !ok {
			continue
		}
		mark := "[" + strconv.Itoa(f.Index) + "]"
		ls := r.blocks(f, depth+1, true)
		if len(ls) == 0 || ls[0].code || ls[0].quoted {
			ls = append([]line{{s: mark}}, ls...)
		} else {
			ls[0].s = mark + " " + ls[0].s
		}
		out = append(out, ls...)
	}
	if len(out) == 0 {
		return nil
	}
	return append([]line{{s: ruleLine}}, out...)
}

// inlines renders the inline children of n as escaped mrkdwn; hard line breaks are "\n".
func (r *renderer) inlines(n gast.Node, st style) string {
	var b strings.Builder
	for ch := n.FirstChild(); ch != nil; ch = ch.NextSibling() {
		r.inline(&b, ch, st)
	}
	return b.String()
}

func (r *renderer) inline(b *strings.Builder, n gast.Node, st style) {
	switch n := n.(type) {
	case *gast.Text:
		v := n.Segment.Value(r.src)
		if n.IsRaw() {
			b.WriteString(escape(string(v)))
		} else {
			b.WriteString(escape(unescape(v)))
		}
		switch {
		case n.HardLineBreak():
			b.WriteByte('\n')
		case n.SoftLineBreak():
			b.WriteByte(' ')
		}
	case *gast.String:
		v := string(n.Value)
		if !n.IsRaw() && !n.IsCode() {
			v = unescape(n.Value)
		}
		b.WriteString(escape(v))
	case *gast.CodeSpan:
		var c strings.Builder
		for ch := n.FirstChild(); ch != nil; ch = ch.NextSibling() {
			switch t := ch.(type) {
			case *gast.Text:
				c.WriteString(strings.ReplaceAll(string(t.Segment.Value(r.src)), "\n", " "))
			case *gast.String:
				c.Write(t.Value)
			}
		}
		code := escape(c.String())
		// Slack cannot put a backtick inside inline code.
		if st.plain || code == "" || strings.Contains(code, "`") {
			b.WriteString(code)
			return
		}
		b.WriteString("`" + code + "`")
	case *gast.Emphasis:
		if n.Level >= 2 {
			r.styled(b, n, st, "*", st.bold, func(s *style) { s.bold = true })
			return
		}
		r.styled(b, n, st, "_", st.italic, func(s *style) { s.italic = true })
	case *east.Strikethrough:
		r.styled(b, n, st, "~", st.strike, func(s *style) { s.strike = true })
	case *gast.Link:
		inner := st
		inner.depth++
		inner.link = true
		if st.link || st.depth >= maxInlineDepth {
			b.WriteString(r.inlines(n, inner))
			return
		}
		label := r.inlines(n, inner)
		d := r.dest(n.Destination)
		if r.link(d.url) {
			writeLink(b, d.url, label, st.plain)
			return
		}
		if label == "" && r.spend(len(d.text)) {
			label = escape(d.text)
		}
		b.WriteString(label)
	case *gast.AutoLink:
		label := string(n.Label(r.src))
		dest := string(n.URL(r.src))
		if n.AutoLinkType == gast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(dest), "mailto:") {
			dest = "mailto:" + dest
		}
		if u, ok := allowedURL(dest); ok && !st.link && st.depth < maxInlineDepth && r.link(u) {
			writeLink(b, u, escape(label), st.plain)
			return
		}
		b.WriteString(escape(label))
	case *gast.Image:
		inner := st
		inner.depth++
		inner.link, inner.plain = true, true
		label := "🖼"
		if alt := r.inlines(n, inner); alt != "" {
			label += " " + alt
		}
		if d := r.dest(n.Destination); !st.link && st.depth < maxInlineDepth && r.link(d.url) {
			writeLink(b, d.url, label, st.plain)
			return
		}
		b.WriteString(label)
	case *east.FootnoteLink:
		b.WriteString("[" + strconv.Itoa(n.Index) + "]")
	case *east.FootnoteBacklink, *east.TaskCheckBox:
	default:
		b.WriteString(r.inlines(n, st))
	}
}

// styled writes the children of n between two marks, unless that style is already open.
func (r *renderer) styled(b *strings.Builder, n gast.Node, st style, mark string, open bool, set func(*style)) {
	inner := st
	inner.depth++
	set(&inner)
	s := r.inlines(n, inner)
	if open || st.plain || st.depth >= maxInlineDepth {
		b.WriteString(s)
		return
	}
	b.WriteString(wrap(s, mark))
}

// wrap puts mark around the text of every line of s: a Slack style does not cross lines, and needs text next to
// both delimiters.
func wrap(s, mark string) string {
	var b strings.Builder
	for i, l := range strings.Split(s, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		t := strings.Trim(l, " \t")
		if t == "" {
			b.WriteString(l)
			continue
		}
		start := strings.Index(l, t)
		b.WriteString(l[:start] + mark + t + mark + l[start+len(t):])
	}
	return b.String()
}

// writeLink writes a link to u, which allowedURL returned. label is escaped already. This is the only place
// that writes a literal "<".
func writeLink(b *strings.Builder, u, label string, plain bool) {
	target := strings.ReplaceAll(u, "&", "&amp;")
	label = strings.TrimSpace(strings.ReplaceAll(label, "\n", " "))
	same := label == "" || label == target
	switch {
	case plain && same:
		b.WriteString(target)
	case plain:
		b.WriteString(label + " (" + target + ")")
	case same:
		b.WriteString("<" + target + ">")
	default:
		b.WriteString("<" + target + "|" + label + ">")
	}
}
