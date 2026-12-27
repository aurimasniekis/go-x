package mrkdwn

import (
	"strings"
	"unicode/utf8"
)

const (
	// MessageLimit is the length that Slack recommends for the text of one
	// message, and the limit [Split] uses when its limit is 0 or less.
	MessageLimit = 4000
	// MinLimit is the smallest limit of [Split]; a smaller one is raised to it.
	MinLimit = 16

	// openCode and closeCode are added around the pieces of a code block that is cut.
	openCode  = fence + "\n"
	closeCode = "\n" + fence
	wrapLen   = len(openCode) + len(closeCode)
)

type kind uint8

const (
	kindText kind = iota
	kindNewline
	kindSpace
	kindFence
)

// piece is a part of the text that is not cut.
type piece struct {
	s    string
	n    int // characters
	kind kind
	// inCode is set when a cut before this piece is inside a code block; noCut when such a cut would leave a part of
	// a block empty. open is the index of the block's opening fence.
	inCode, noCut bool
	open          int
}

// Split cuts mrkdwn, such as the result of [FromMarkdown] or [Escape], into
// parts of at most limit characters (Unicode code points). A limit of 0 or
// less means [MessageLimit], and a limit under [MinLimit] is raised to it.
//
// A <...> control sequence or link and an escape ("&amp;", "&lt;", "&gt;") are
// never cut. Cuts are preferred at blank lines, then at lines, then at spaces.
// A code block that fits into one part is not cut. A longer one is cut at
// lines where possible, each piece closed and reopened with "```", which
// counts towards the limit.
//
// A <...> sequence that cannot fit into one part (longer than limit, or than
// limit-8 inside a code block) is turned into plain text: its "<" and ">" are
// written as "&lt;" and "&gt;" and it is cut like other text. The link or
// mention then shows as written and does nothing.
//
// Apart from that and the added fences, the parts hold the text in order; only
// the line breaks and spaces at a cut are dropped, as are parts that would hold
// nothing else. A style or quote that crosses a cut is not reopened. Split adds
// no "<", so it never makes a control sequence that the text does not have.
// Text without anything but spaces and line breaks gives nil.
func Split(text string, limit int) []string {
	if limit <= 0 {
		limit = MessageLimit
	}
	limit = max(limit, MinLimit)
	if strings.Trim(text, " \n") == "" {
		return nil
	}
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}
	ps := pieces(text, limit)
	// size[i] is the number of characters of the pieces before i.
	size := make([]int, len(ps)+1)
	for i, p := range ps {
		size[i+1] = size[i] + p.n
	}
	closer := markBlocks(ps)

	var parts []string
	for pos := 0; pos < len(ps); {
		cut := findCut(ps, size, closer, pos, limit)
		if part := render(ps, pos, cut); part != "" {
			parts = append(parts, part)
		}
		// Line breaks at a cut are dropped, and so are spaces, but not the indentation of a line.
		for pos = cut; pos < len(ps) && !ps[pos].inCode; pos++ {
			if k := ps[pos].kind; k != kindNewline && (k != kindSpace || ps[pos-1].kind == kindNewline) {
				break
			}
		}
	}
	return parts
}

// pieces divides text into what must stay together, turning sequences that cannot fit into a part into plain text.
func pieces(text string, limit int) []piece {
	var ps []piece
	var fences []int
	// Fences pair up in order; a last one without a partner is ordinary text.
	for i := 0; i < len(text); {
		p := next(text[i:])
		if p.kind == kindFence {
			fences = append(fences, len(ps))
		}
		ps = append(ps, p)
		i += len(p.s)
	}
	if len(fences)%2 == 1 {
		ps[fences[len(fences)-1]].kind = kindText
	}
	out := make([]piece, 0, len(ps))
	inCode := false
	for _, p := range ps {
		room := limit
		if inCode {
			room -= wrapLen
		}
		if p.kind == kindFence {
			inCode = !inCode
		}
		if p.n <= room || p.s[0] != '<' {
			out = append(out, p)
			continue
		}
		out = append(out, piece{s: "&lt;", n: 4})
		inner := p.s[1 : len(p.s)-1]
		for i := 0; i < len(inner); {
			q := next(inner[i:])
			if q.kind == kindFence {
				q.kind = kindText
			}
			out = append(out, q)
			i += len(q.s)
		}
		out = append(out, piece{s: "&gt;", n: 4})
	}
	return out
}

// next returns the piece at the start of s, which is not empty.
func next(s string) piece {
	switch s[0] {
	case '\n':
		return piece{s: s[:1], n: 1, kind: kindNewline}
	case ' ':
		return piece{s: s[:1], n: 1, kind: kindSpace}
	case '<':
		if n := strings.IndexAny(s[1:], "<>"); n >= 0 && s[1+n] == '>' {
			return piece{s: s[:n+2], n: utf8.RuneCountInString(s[:n+2])}
		}
	case '&':
		if _, n := slackEntity(s); n > 0 {
			return piece{s: s[:n], n: n}
		}
	case '`':
		if strings.HasPrefix(s, fence) {
			return piece{s: fence, n: len(fence), kind: kindFence}
		}
	}
	_, n := utf8.DecodeRuneInString(s)
	return piece{s: s[:n], n: 1}
}

// markBlocks sets inCode, noCut and open, and returns the index of the closing fence of every opening one.
func markBlocks(ps []piece) map[int]int {
	closer := map[int]int{}
	open := -1
	for i := range ps {
		if open >= 0 {
			ps[i].inCode, ps[i].open = true, open
		}
		if ps[i].kind != kindFence {
			continue
		}
		if open < 0 {
			open = i
			continue
		}
		closer[open] = i
		for _, j := range []int{open + 1, open + 2, i - 1, i} {
			switch {
			case j <= open || j > i:
			case j == open+2 && ps[open+1].kind != kindNewline:
			case j == i-1 && ps[i-1].kind != kindNewline:
			default:
				ps[j].noCut = true
			}
		}
		open = -1
	}
	return closer
}

// findCut returns the end of the part that starts at pos.
func findCut(ps []piece, size []int, closer map[int]int, pos, limit int) int {
	used := 0
	if ps[pos].inCode {
		used = len(openCode)
	}
	floor := limit / 4
	best, bestPrio, last := -1, -1, -1
	forced := pos + 1
	for e := pos + 1; e <= len(ps); e++ {
		n := used + size[e] - size[pos]
		if n > limit {
			break
		}
		if e < len(ps) && ps[e].inCode {
			if n+len(closeCode) > limit {
				continue
			}
			forced = e
			if ps[e].noCut {
				continue
			}
		} else {
			forced = e
		}
		if e == len(ps) {
			return e
		}
		last = e
		if prio := priority(ps, e); n > floor && prio >= bestPrio {
			best, bestPrio = e, prio
		}
	}
	switch {
	case best >= 0:
	case last >= 0:
		best = last
	default:
		return forced
	}
	// A code block that fits into a part of its own starts one.
	if p := ps[best]; p.inCode && p.open > pos && size[closer[p.open]+1]-size[p.open] <= limit && !blank(ps[pos:p.open]) {
		return p.open
	}
	return best
}

// priority rates a cut before ps[e].
func priority(ps []piece, e int) int {
	prev := ps[e-1].kind
	if ps[e].inCode {
		switch prev {
		case kindNewline:
			return 2
		case kindSpace:
			return 1
		case kindText, kindFence:
		}
		return 0
	}
	switch {
	case prev == kindNewline && e >= 2 && ps[e-2].kind == kindNewline:
		return 4
	case prev == kindNewline, prev == kindFence, ps[e].kind == kindFence:
		return 3
	case prev == kindSpace:
		return 2
	}
	return 0
}

// blank reports whether the pieces hold only spaces, line breaks and fences.
func blank(ps []piece) bool {
	for _, p := range ps {
		if p.kind == kindText {
			return false
		}
	}
	return true
}

// render returns the part made of ps[lo:hi], closing and reopening a code block that is cut; "" when there is nothing
// but spaces in it.
func render(ps []piece, lo, hi int) string {
	if blank(ps[lo:hi]) {
		return ""
	}
	cutBefore := ps[lo].inCode
	cutAfter := hi < len(ps) && ps[hi].inCode
	end := hi
	if cutAfter {
		if ps[end-1].kind == kindNewline {
			end--
		}
	} else {
		for end > lo && (ps[end-1].kind == kindNewline || ps[end-1].kind == kindSpace) {
			end--
		}
	}
	var b strings.Builder
	if cutBefore {
		b.WriteString(openCode)
	}
	for _, p := range ps[lo:end] {
		b.WriteString(p.s)
	}
	if cutAfter {
		b.WriteString(closeCode)
	}
	return b.String()
}
