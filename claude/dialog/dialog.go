package dialog

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Dialog is a dialog recognized on a screen: its lines, its options and
// the option the selection cursor is on.
//
// Dialog is a plain value: safe for concurrent use as long as nobody
// modifies its slices.
type Dialog struct {
	// Lines are the dialog's lines, from its first line (below the last
	// horizontal rule above the options) to the screen's last non-empty
	// line, with trailing spaces removed.
	Lines []string
	// Options are the option texts, top to bottom, without the cursor,
	// the number ("1. ") or the current-value check mark ("✔ ").
	Options []string
	// Cursor is the index in Options of the option the cursor is on.
	Cursor int
	// Weak is set when the dialog has neither a confirm footer nor a
	// numbered option list, only a cursor in a block of at least two
	// options, as Claude Code's theme picker draws it. A prompt holding
	// several lines of typed text looks the same, so a weak dialog counts
	// only when a registry entry matches it and is never reported as
	// unknown on its own.
	Weak bool
}

var (
	// reCursor is an option line with Claude Code's selection cursor.
	// Text must follow it: a cursor alone is the plain input prompt.
	reCursor = regexp.MustCompile(`^\s*❯\s+(\S.*)$`)
	// reNumbered is a numbered option ("1. Yes", "❯ 2. No").
	reNumbered = regexp.MustCompile(`^\s*(?:❯\s+)?(\d{1,2})\.\s+\S`)
	// reFooter is the confirm footer of a selection dialog.
	reFooter = regexp.MustCompile(`(?i)(enter to (confirm|select|continue|submit)|esc to (cancel|exit|go back|start without|skip)|\(y/n\)|\[y/n\]|↑/↓ to (select|navigate))`)
	// reRule is a horizontal rule (the top of a dialog box).
	reRule = regexp.MustCompile(`^\s*[─━╌—-]{20,}\s*$`)
	// rePreview is a rule of the preview box the theme picker draws below
	// its options, and reHint the hint line below that box.
	rePreview = regexp.MustCompile(`^\s*╌{20,}\s*$`)
	reHint    = regexp.MustCompile(`^\s*Syntax theme: `)
	// reCheck is the current-value mark in front of an option ("❯ ✔ Auto").
	reCheck  = regexp.MustCompile(`^[✔✓]\s+`)
	reNumber = regexp.MustCompile(`^\d{1,2}\.\s+`)
	reSpaces = regexp.MustCompile(`\s+`)
	reNever  = regexp.MustCompile(`(?i)(do you want to (proceed|make this edit|create|allow|run|fetch|use)|don't ask again|permission|approv|allow (once|always)|\bdeny\b|bash command|tool use|login|log in|sign in|api key|password|token|credential|oauth|authenticat|trust this (mcp|server|hook))`)
)

// Never reports whether a dialog's lines are on the never-answer list:
// permission and tool approval prompts, login and credential prompts,
// and the trust of MCP servers or hooks. [Classify] reports such a
// dialog as [Unknown] with [SignalNever] and never answers it, unless a
// registry entry exempts exactly its own lines (Entry.NeverExempt).
//
// The list is a set of words and phrases matched case-insensitively
// anywhere in the lines, so it errs on the side of not answering.
func Never(lines []string) bool {
	return reNever.MatchString(strings.Join(lines, "\n"))
}

// Find returns the dialog on a screen, as herdr-core's terminal.read
// returns it (plain text, no escape sequences), and whether there is one.
//
// A dialog is an option line with the selection cursor ("❯ Yes") and
// either a confirm footer below the options ("Enter to confirm · Esc to
// cancel"), at least two numbered options, or (Weak) a block of at least
// two options. It must be the bottom of the screen: below its options
// there may be only blank lines, its footer and the theme picker's
// preview box. Options with a cursor higher up (in a transcript above
// the input box) are text, not a dialog, and so is the plain input
// prompt ("❯ " with or without typed text on one line).
func Find(screen string) (Dialog, bool) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r", ""), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	cur := -1
	for i, l := range slices.Backward(lines) {
		if reCursor.MatchString(l) {
			cur = i
			break
		}
	}
	if cur < 0 {
		return Dialog{}, false
	}
	// The option block: the contiguous lines around the cursor line that
	// are indented at least as far as its option text.
	col := textColumn(lines[cur])
	first, last := cur, cur
	for first > 0 && isOption(lines[first-1], col) {
		first--
	}
	for last+1 < len(lines) && isOption(lines[last+1], col) {
		last++
	}
	if !bottomOf(lines[last+1:]) {
		return Dialog{}, false
	}
	numbered := 0
	for _, l := range lines[first : last+1] {
		if reNumbered.MatchString(l) {
			numbered++
		}
	}
	footer := slices.ContainsFunc(lines[last+1:], reFooter.MatchString)
	weak := !footer && numbered < 2
	if weak && last == first {
		return Dialog{}, false
	}
	top := 0
	for i := first - 1; i >= 0; i-- {
		if reRule.MatchString(lines[i]) {
			top = i + 1
			break
		}
	}
	d := Dialog{Lines: slices.Clone(lines[top:]), Weak: weak}
	for i, l := range lines[first : last+1] {
		t := strings.TrimSpace(l)
		if m := reCursor.FindStringSubmatch(l); m != nil {
			t = m[1]
			d.Cursor = i
		}
		t = reCheck.ReplaceAllString(t, "")
		t = reNumber.ReplaceAllString(t, "")
		d.Options = append(d.Options, strings.TrimSpace(t))
	}
	return d, true
}

// bottomOf reports whether the lines below a dialog's options are only
// what a dialog draws there: blank lines, its confirm footer and the
// theme picker's preview (a box between ╌ rules, then its "Syntax theme:"
// hint). Anything else, such as the input box with its ─ rules, means
// the options are not the bottom of the screen.
func bottomOf(below []string) bool {
	box := 0 // 0: before the preview box, 1: inside it, 2: after it
	for _, l := range below {
		switch {
		case box == 1:
			if rePreview.MatchString(l) {
				box = 2
			}
		case strings.TrimSpace(l) == "" || reFooter.MatchString(l):
		case box == 0 && rePreview.MatchString(l):
			box = 1
		case box == 2 && reHint.MatchString(l):
		default:
			return false
		}
	}
	return box != 1
}

// isOption reports whether a line can belong to the option block of a
// cursor line whose option text starts at column col: not blank, not a
// rule or footer, and indented at least as far as the cursor's option (a
// dialog's title and body sit further left).
func isOption(l string, col int) bool {
	if strings.TrimSpace(l) == "" || reRule.MatchString(l) || reFooter.MatchString(l) {
		return false
	}
	if reCursor.MatchString(l) {
		return true
	}
	return utf8.RuneCountInString(l)-utf8.RuneCountInString(strings.TrimLeft(l, " ")) >= col
}

// textColumn is the column, in runes, where the option text of a cursor
// line starts.
func textColumn(l string) int {
	m := reCursor.FindStringSubmatchIndex(l)
	if m == nil {
		return 0
	}
	return utf8.RuneCountInString(l[:m[2]])
}

// Has reports whether text appears on the dialog's lines, with runs of
// white space (line breaks included) compared as one space, so a
// sentence wrapped over two lines still matches.
func (d Dialog) Has(text string) bool {
	return strings.Contains(squash(strings.Join(d.Lines, " ")), squash(text))
}

func squash(s string) string { return strings.TrimSpace(reSpaces.ReplaceAllString(s, " ")) }

// hasOptions reports whether every one of opts is among the options.
func (d Dialog) hasOptions(opts ...string) bool {
	for _, o := range opts {
		if !slices.Contains(d.Options, o) {
			return false
		}
	}
	return true
}

// Select returns the herdr-core key names ("up", "down", "enter") that
// move the cursor to the first option starting with prefix and confirm
// it. It returns false when no option starts with prefix.
func (d Dialog) Select(prefix string) ([]string, bool) {
	for i, o := range d.Options {
		if !strings.HasPrefix(o, prefix) {
			continue
		}
		var keys []string
		for n := i - d.Cursor; n > 0; n-- {
			keys = append(keys, "down")
		}
		for n := d.Cursor - i; n > 0; n-- {
			keys = append(keys, "up")
		}
		return append(keys, "enter"), true
	}
	return nil, false
}

// maxWrapBreaks bounds the readings betweenVariants considers.
const maxWrapBreaks = 8

// betweenVariants is like [Dialog.Between] but returns every plausible
// reading of the text. The terminal wraps at spaces as well as inside
// words, so a break that does not follow a "/" may hide a space: such a
// break is read both joined and with a single space. More than
// maxWrapBreaks ambiguous breaks yields no reading (false).
func (d Dialog) betweenVariants(after, before string) ([]string, bool) {
	start := -1
	for i, l := range d.Lines {
		if start >= 0 && strings.Contains(l, before) {
			variants := []string{""}
			var prev string
			for n, x := range d.Lines[start+1 : i] {
				x = strings.TrimSpace(x)
				ambiguous := n > 0 && !strings.HasSuffix(prev, "/")
				var next []string
				for _, v := range variants {
					next = append(next, v+x)
					if ambiguous {
						next = append(next, v+" "+x)
					}
				}
				if len(next) > 1<<maxWrapBreaks {
					return nil, false
				}
				variants, prev = next, x
			}
			return variants, true
		}
		if start < 0 && strings.Contains(l, after) {
			start = i
		}
	}
	return nil, false
}

// Between returns the text of the dialog's lines strictly between the
// first line containing after and the next line containing before, each
// line trimmed and joined without a separator (a long path wraps over
// several lines). It returns false when either line is missing.
func (d Dialog) Between(after, before string) (string, bool) {
	start := -1
	for i, l := range d.Lines {
		if start < 0 && strings.Contains(l, after) {
			start = i
			continue
		}
		if start >= 0 && strings.Contains(l, before) {
			var b strings.Builder
			for _, x := range d.Lines[start+1 : i] {
				b.WriteString(strings.TrimSpace(x))
			}
			return b.String(), true
		}
	}
	return "", false
}
