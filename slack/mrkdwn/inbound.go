package mrkdwn

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The kinds of ID that the name function of [ToMarkdown] is asked about.
const (
	// KindUser is a user ID, from <@U123>.
	KindUser = "user"
	// KindChannel is a channel ID, from <#C123>.
	KindChannel = "channel"
	// KindUserGroup is a user group ID, from <!subteam^S123>.
	KindUserGroup = "usergroup"
)

const (
	// maxName is the longest name of a mention that is used, in characters.
	maxName = 200
	// maxNames is the number of bytes of names, returned by the name function, that one result holds: a name is
	// longer than the mention it replaces.
	maxNames = MaxSource
)

// wwwRE matches the start of a bare "www." address.
var wwwRE = regexp.MustCompile(`(?i)(www)\.`)

// ToMarkdown converts the text of a received Slack message to Markdown.
//
// name returns the display name for an ID of kind [KindUser], [KindChannel]
// or [KindUserGroup]; it may be nil. When it returns "", the label of the
// mention is used, else the ID. A user or user group is written as "@name" and
// a channel as "#name". <!here>, <!channel> and <!everyone> become "@here",
// "@channel" and "@everyone", which [FromMarkdown] keeps as plain text, and a
// date becomes its fallback text. <url|label> becomes [label](url) and <url>
// becomes <url>, for the URLs that [FromMarkdown] links; others stay text.
//
// *bold*, _italic_, ~strikethrough~, code, code blocks, quotes (">" and ">>>")
// and lists keep their meaning, and line breaks stay line breaks. Other
// Markdown metacharacters of the text, of labels and of the names are
// escaped, also where they would start a heading, a list, a rule or a code
// block. In code blocks and inline code, mentions and links are written as
// their names and URLs, and backticks in a name become "'". A zero-width space
// is put into a name where it would read as a URL or an e-mail address, and
// after the "@" of a mention that directly follows text.
//
// The input and what name returns are untrusted. ToMarkdown never panics, and
// text longer than [MaxSource] bytes is cut and ends with "…". name is called
// on the caller's goroutine, once for every mention until the names it
// returned hold 128 KiB; later mentions are written with their label or ID.
func ToMarkdown(text string, name func(kind, id string) string) string {
	text, cut := clean(text)
	c := inbound{name: name}
	// Code blocks first: nothing else is read inside them.
	for {
		i := strings.Index(text, fence)
		if i < 0 {
			break
		}
		n := strings.Index(text[i+len(fence):], fence)
		if n < 0 {
			break
		}
		c.text(strings.TrimRight(text[:i], " "))
		c.code(text[i+len(fence) : i+len(fence)+n])
		text = strings.TrimLeft(text[i+2*len(fence)+n:], " ")
	}
	c.text(text)
	if cut {
		c.block()
		c.out.WriteString("\n" + ellipsis)
	}
	return strings.Trim(c.out.String(), "\n")
}

// lineKind is what the last written line is, which decides how the next one can follow it.
type lineKind uint8

const (
	blankLine lineKind = iota
	textLine
	listLine
	quoteLine
	codeLine
)

type inbound struct {
	name func(kind, id string) string
	// names is the number of bytes of names used so far.
	names int
	out   strings.Builder
	last  lineKind
	// quoteAll is set after ">>>", which quotes the rest of the message.
	quoteAll bool
}

// block ends the current line and leaves a blank one after it.
func (c *inbound) block() {
	if c.out.Len() == 0 {
		return
	}
	if c.last != blankLine {
		c.out.WriteByte('\n')
	}
	c.last = blankLine
}

// put writes one line of the given kind, joining it to the previous one so that Markdown keeps them apart: a
// backslash makes a hard line break inside a paragraph or a quote, and a blank line ends a list or a quote.
func (c *inbound) put(s string, kind lineKind, quoted bool) {
	if quoted {
		s = strings.TrimRight("> "+s, " ")
		if kind == textLine {
			kind = quoteLine
		}
	}
	// In a quote too, a line after a list would continue its last item.
	if quoted && kind == quoteLine && c.last == listLine && s != ">" {
		c.out.WriteString("\n>")
	}
	if c.out.Len() > 0 {
		switch {
		case c.last == blankLine:
		case c.last == kind && (kind == textLine || kind == quoteLine && s != ">" && !strings.HasSuffix(c.out.String(), "\n>")):
			c.out.WriteByte('\\')
		case c.last == quoteLine && kind != quoteLine, c.last == listLine && kind == textLine:
			c.out.WriteByte('\n')
		}
		c.out.WriteByte('\n')
	}
	c.out.WriteString(s)
	c.last = kind
}

// code writes the content of a code block.
func (c *inbound) code(body string) {
	body = c.plain(strings.TrimSuffix(strings.TrimPrefix(body, "\n"), "\n"))
	if body == "" {
		return
	}
	mark := strings.Repeat("`", max(3, longestRun(body)+1))
	quoted := c.quoteAll
	if c.last != blankLine && !quoted {
		c.put("", blankLine, false)
	}
	c.put(mark, codeLine, quoted)
	for l := range strings.SplitSeq(body, "\n") {
		c.put(l, codeLine, quoted)
	}
	c.put(mark, codeLine, quoted)
}

// text writes text outside code blocks, line by line.
func (c *inbound) text(s string) {
	s = strings.TrimSuffix(strings.TrimPrefix(s, "\n"), "\n")
	if s == "" {
		return
	}
	for l := range strings.SplitSeq(s, "\n") {
		c.line(l)
	}
}

func (c *inbound) line(l string) {
	quoted := c.quoteAll
	if !quoted {
		for _, p := range []string{"&gt;&gt;&gt;", ">>>"} {
			if rest, ok := strings.CutPrefix(l, p); ok {
				l, quoted, c.quoteAll = rest, true, true
				break
			}
		}
	}
	for _, p := range []string{"&gt;", ">"} {
		if rest, ok := strings.CutPrefix(l, p); ok && !quoted {
			l, quoted = rest, true
		}
	}
	if quoted {
		l = strings.TrimPrefix(l, " ")
	}
	body := strings.TrimLeft(l, " \t")
	indent := l[:len(l)-len(body)]
	if body == "" {
		if quoted {
			c.put("", quoteLine, true)
		} else if c.out.Len() > 0 {
			c.put("", blankLine, false)
		}
		return
	}
	mark, rest, list := listMarker(body)
	if list {
		// An item of which nothing is left, such as a date without a fallback, is dropped.
		md := escapeTaskBox(escapeBlockStart(c.inline(rest, 0)))
		if md == "" {
			return
		}
		// A first item indented by four columns would be a code block.
		if c.last != listLine {
			indent = ""
		}
		if c.last == textLine {
			c.put("", blankLine, false)
		}
		c.put(indent+mark+md, listLine, quoted)
		return
	}
	var lead strings.Builder
	for _, r := range indent {
		if r == '\t' {
			lead.WriteString("&#9;")
		} else {
			lead.WriteString("&#32;")
		}
	}
	// A line of which nothing is left, such as a date without a fallback, is dropped.
	if md := escapeBlockStart(c.inline(body, 0)); md != "" {
		c.put(lead.String()+md, textLine, quoted)
	}
}

// escapeBlockStart escapes what at the start of md, the Markdown of a line or of a list item, would start a heading,
// a list, a rule, a setext underline or a table. Other blocks start with characters that are escaped everywhere.
func escapeBlockStart(md string) string {
	md = strings.TrimLeft(md, " \t")
	if md == "" {
		return ""
	}
	switch first := md[0]; {
	case first == '#':
		if rest := strings.TrimLeft(md, "#"); rest == "" || rest[0] == ' ' || rest[0] == '\t' {
			return "\\" + md
		}
	case first == '-', first == '+', first == '=', first == ':' && strings.Trim(md, ":- \t") == "":
		return "\\" + md
	case first >= '0' && first <= '9':
		n := len(md) - len(strings.TrimLeft(md, "0123456789"))
		if n < len(md) && (md[n] == '.' || md[n] == ')') {
			return md[:n] + "\\" + md[n:]
		}
	}
	return md
}

// escapeTaskBox writes the label of a link that starts a list item as a character reference where it would be read
// as a task box: "x", "X" or a space.
func escapeTaskBox(md string) string {
	if len(md) > 2 && md[0] == '[' && md[2] == ']' && strings.IndexByte("xX \t\r\n\f", md[1]) >= 0 {
		return "[&#" + strconv.Itoa(int(md[1])) + ";" + md[2:]
	}
	return md
}

// listMarker splits a list line into its Markdown marker and its text.
func listMarker(s string) (mark, rest string, ok bool) {
	for _, p := range []string{"• ", "◦ ", "- "} {
		if rest, ok := strings.CutPrefix(s, p); ok && strings.Trim(rest, "- ") != "" {
			return "- ", rest, true
		}
	}
	n := len(s) - len(strings.TrimLeft(s, "0123456789"))
	if n > 0 && n < 10 && strings.HasPrefix(s[n:], ". ") {
		return s[:n+2], s[n+2:], true
	}
	return "", "", false
}

// token is a piece of a line: a character, the content of inline code, or a finished piece of Markdown.
type token struct {
	r    rune
	md   string
	code string
	// mark is the Markdown of a paired style delimiter.
	mark string
}

// inline converts one line. depth is the number of link labels above it.
func (c *inbound) inline(s string, depth int) string {
	var toks []token
	// noTick is set when no further backtick closes a code span.
	noTick := false
	// run holds the content of the last code token: appending to a string for every span would be quadratic.
	var run strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '<':
			if n := strings.IndexAny(s[i+1:], "<>"); n >= 0 && s[i+1+n] == '>' {
				// An empty piece would let what is around it run together.
				if md := c.sequence(s[i+1:i+1+n], depth); md != "" {
					toks = append(toks, token{md: md})
				}
				i += n + 2
				continue
			}
		case '`':
			if !noTick {
				n := strings.IndexByte(s[i+1:], '`')
				if n > 0 {
					// Two code spans side by side would share their backticks, so they become one.
					if code := c.plain(s[i+1 : i+1+n]); code != "" {
						if len(toks) == 0 || toks[len(toks)-1].code == "" {
							toks = append(toks, token{})
							run.Reset()
						}
						run.WriteString(code)
						toks[len(toks)-1].code = run.String()
					}
					i += n + 2
					continue
				}
				noTick = n < 0
			}
		case '&':
			if r, n := slackEntity(s[i:]); n > 0 {
				toks = append(toks, token{r: r})
				i += n
				continue
			}
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		toks = append(toks, token{r: r})
		i += n
	}
	pair(toks)
	separate(toks)
	var b strings.Builder
	for _, t := range toks {
		switch {
		case t.mark != "":
			b.WriteString(t.mark)
		case t.md != "":
			b.WriteString(t.md)
		case t.code != "":
			b.WriteString(codeSpan(t.code))
		case t.r != 0:
			writeEscaped(&b, t.r)
		}
	}
	return b.String()
}

func (t token) finished() bool { return t.md != "" || t.code != "" }

// separate keeps neighboring tokens from reading as something else in Markdown: a "!" before a link would make an
// image, and text before the "@" of a mention could make an e-mail address with the name.
func separate(toks []token) {
	// text is set when something other than a space is before the token; style marks do not count.
	text := false
	for i := range toks {
		t := &toks[i]
		if i+1 < len(toks) && strings.HasPrefix(toks[i+1].md, "[") {
			if t.r == '!' && t.mark == "" {
				t.md = `\!`
			} else if rest, ok := strings.CutSuffix(t.md, "!"); ok {
				t.md = rest + `\!`
			}
		}
		if text && strings.HasPrefix(t.md, "@") {
			t.md = "@" + zeroWidthSpace + strings.TrimPrefix(t.md[1:], zeroWidthSpace)
		}
		if t.mark == "" {
			text = t.finished() || !unicode.IsSpace(t.r)
		}
	}
}

// pair marks the "*", "_" and "~" tokens that open and close a style, as Slack reads them: an opener follows a
// space or punctuation and precedes text, a closer the other way round.
func pair(toks []token) {
	boundary := func(i int) bool {
		if i < 0 || i >= len(toks) || toks[i].finished() {
			return true
		}
		return unicode.IsSpace(toks[i].r) || unicode.IsPunct(toks[i].r) || unicode.IsSymbol(toks[i].r)
	}
	space := func(i int) bool {
		return i < 0 || i >= len(toks) || (!toks[i].finished() && unicode.IsSpace(toks[i].r))
	}
	// open holds the positions of the open delimiters, at most one of each kind.
	var open []int
	for i, t := range toks {
		if t.finished() || (t.r != '*' && t.r != '_' && t.r != '~') {
			continue
		}
		at := -1
		for j, o := range open {
			if toks[o].r == t.r {
				at = j
			}
		}
		switch {
		case at >= 0 && open[at] < i-1 && !space(i-1) && boundary(i+1):
			mark := map[rune]string{'*': "**", '_': "*", '~': "~~"}[t.r]
			toks[open[at]].mark, toks[i].mark = mark, mark
			open = open[:at]
		case at < 0 && boundary(i-1) && !space(i+1):
			open = append(open, i)
		}
	}
}

// sequence converts the inside of a <...> control sequence.
func (c *inbound) sequence(s string, depth int) string {
	target, label, _ := strings.Cut(s, "|")
	switch {
	case strings.HasPrefix(target, "@"), strings.HasPrefix(target, "#"), strings.HasPrefix(target, "!"):
		if rest, ok := strings.CutPrefix(target, "!date^"); ok {
			// <!date^timestamp^format^link|fallback>
			if f := strings.SplitN(rest, "^", 3); len(f) == 3 {
				if u, ok := allowedURL(decode(f[2])); ok {
					// A date without a fallback would be a link with no text.
					if md := c.inline(label, depth+1); strings.TrimSpace(md) != "" {
						return markdownLink(md, u)
					}
					return "<" + u + ">"
				}
			}
		}
		return escapeMarkdown(c.mention(target, label))
	}
	u, ok := allowedURL(decode(target))
	switch {
	case ok && depth == 0 && label != "" && label != target:
		return markdownLink(c.inline(label, depth+1), u)
	case ok && depth == 0:
		return "<" + u + ">"
	case oneLine(decode(label)) != "":
		return escapeMarkdown(oneLine(decode(label)))
	}
	return escapeMarkdown("<" + decode(target) + ">")
}

// mention returns the text of a mention, special mention or date; target starts with "@", "#" or "!".
func (c *inbound) mention(target, label string) string {
	label = oneLine(decode(label))
	kind, id, prefix := KindUser, target[1:], "@"
	switch target[0] {
	case '#':
		kind, prefix = KindChannel, "#"
	case '!':
		command, arg, _ := strings.Cut(target[1:], "^")
		switch command {
		case "date":
			return label
		case "subteam":
			kind, id = KindUserGroup, arg
		case "here", "channel", "everyone":
			return "@" + command
		default:
			if label != "" {
				return label
			}
			return "!" + oneLine(decode(target[1:]))
		}
	}
	if v := c.lookup(kind, id); v != "" {
		return prefix + unlink(strings.TrimPrefix(v, prefix))
	}
	v := label
	if v == "" {
		v = oneLine(id)
	}
	return prefix + strings.TrimPrefix(v, prefix)
}

// lookup returns the name of an ID from the name function, or "".
func (c *inbound) lookup(kind, id string) string {
	if c.name == nil || c.names >= maxNames {
		return ""
	}
	v := c.name(kind, id)
	// Only the start of an outsized name is read: maxName characters need no more, unless it is mostly spaces.
	v = oneLine(v[:min(len(v), 8*maxName)])
	c.names += len(v)
	return v
}

// unlink puts a zero-width space where a renderer of GitHub flavored Markdown would read a bare URL or an e-mail
// address in a name.
func unlink(s string) string {
	s = strings.ReplaceAll(s, "://", ":"+zeroWidthSpace+"//")
	s = strings.ReplaceAll(s, "@", "@"+zeroWidthSpace)
	return wwwRE.ReplaceAllString(s, "${1}"+zeroWidthSpace+".")
}

// plain converts the content of code: escapes are decoded and control sequences become their text.
func (c *inbound) plain(s string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			break
		}
		n := strings.IndexAny(s[i+1:], "<>")
		if n < 0 || s[i+1+n] != '>' {
			b.WriteString(decode(s[:i+1]))
			s = s[i+1:]
			continue
		}
		b.WriteString(decode(s[:i]))
		target, label, _ := strings.Cut(s[i+1:i+1+n], "|")
		switch {
		case strings.HasPrefix(target, "@"), strings.HasPrefix(target, "#"), strings.HasPrefix(target, "!"):
			// A backtick in a name would end the code around it.
			b.WriteString(strings.ReplaceAll(c.mention(target, label), "`", "'"))
		case label != "":
			// Slack writes a link typed in code as <url|text>: the text is what was typed.
			b.WriteString(decode(label))
		default:
			b.WriteString(decode(target))
		}
		s = s[i+n+2:]
	}
	b.WriteString(decode(s))
	return b.String()
}

// slackEntity decodes one of the three escapes of Slack text at the start of s.
func slackEntity(s string) (rune, int) {
	switch {
	case strings.HasPrefix(s, "&amp;"):
		return '&', 5
	case strings.HasPrefix(s, "&lt;"):
		return '<', 4
	case strings.HasPrefix(s, "&gt;"):
		return '>', 4
	}
	return 0, 0
}

func decode(s string) string { return unescaper.Replace(s) }

// oneLine makes a name or label safe to put into a line: control characters and line breaks become spaces, and it
// is cut at maxName characters.
func oneLine(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	n := 0
	for i := range s {
		if n == maxName {
			return s[:i]
		}
		n++
	}
	return s
}

// writeEscaped writes r as literal Markdown text.
func writeEscaped(b *strings.Builder, r rune) {
	if strings.ContainsRune("\\`*_[]<>~|&", r) {
		b.WriteByte('\\')
	}
	b.WriteRune(r)
}

func escapeMarkdown(s string) string {
	var b strings.Builder
	for _, r := range s {
		writeEscaped(&b, r)
	}
	return b.String()
}

// markdownLink writes [label](u); u comes from allowedURL, so it has no spaces or angle brackets.
func markdownLink(label, u string) string {
	if strings.ContainsAny(u, "()") {
		u = "<" + u + ">"
	}
	// CommonMark resolves escapes and character references in a destination.
	u = strings.NewReplacer("\\", "%5C", "&", "\\&").Replace(u)
	return "[" + label + "](" + u + ")"
}

// codeSpan wraps s, which holds no backtick, in backticks, padding with spaces where CommonMark would otherwise strip
// one on each side.
func codeSpan(s string) string {
	if strings.HasPrefix(s, " ") && strings.HasSuffix(s, " ") && strings.Trim(s, " ") != "" {
		s = " " + s + " "
	}
	return "`" + s + "`"
}

// longestRun returns the length of the longest run of backticks in s.
func longestRun(s string) int {
	best, n := 0, 0
	for i := range len(s) {
		if s[i] == '`' {
			n++
			best = max(best, n)
		} else {
			n = 0
		}
	}
	return best
}

// breakFences splits every run of three or more backticks with zero-width spaces.
func breakFences(s string) string {
	if !strings.Contains(s, fence) {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r != '`' {
			n = 0
		} else if n++; n == len(fence) {
			b.WriteString(zeroWidthSpace)
			n = 1
		}
		b.WriteRune(r)
	}
	return b.String()
}
