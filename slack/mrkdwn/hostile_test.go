package mrkdwn_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/slack/mrkdwn"
)

// hostileBodies are inputs that are known to be expensive for Markdown parsers, or for this package's own scans.
func hostileBodies() map[string]string {
	lines := func(count int, f func(i int) string) string {
		var b strings.Builder
		for i := range count {
			b.WriteString(f(i))
			b.WriteByte('\n')
		}
		return b.String()
	}
	r := strings.Repeat
	return map[string]string{
		"nested lists by markers":  r("- ", 2000) + "x",
		"nested lists by indent":   lines(1000, func(i int) string { return r(" ", i*2) + "- x" }),
		"nested quotes":            r(">", 5000) + " x",
		"nested quotes per line":   lines(3000, func(i int) string { return r("> ", i%40) + "x" }),
		"unmatched emphasis":       r("*a ", 64000),
		"unmatched emphasis lines": r("*a\n", 64000),
		"nested emphasis":          r("**", 5000) + "x" + r("**", 5000),
		"unclosed links":           r("[a](", 30000),
		"unclosed link paragraphs": r(r("[a](", 250)+"\n\n", 120),
		"nested images":            r("![", 20000) + "x" + r("](u)", 20000),
		"backtick runs":            lines(400, func(i int) string { return r("`", i%50+1) + " a" }),
		"backtick openers":         r("[` ", 40000),
		"character references":     r("&amp;&#x1F600;&#0;&bogus;", 10000),
		"huge body":                r("word ", 400000),
		"long line":                r("x", 500000),
		"wide table":               "|" + r(" a |", 2000) + "\n|" + r("-|", 2000) + "\n" + r("x\n", 40000),
		"tall table":               "| a | b |\n|-|-|\n" + r("x\n", 60000),
		"medium table":             "|" + r("a|", 100) + "\n|" + r("-|", 100) + "\n" + r("x\n", 150),
		"many tables":              r("|"+r("a|", 128)+"\n|"+r("-|", 128)+"\n"+r("x\n", 126)+"\n", 200),
		"repeated reference":       "[a]: https://example.com/" + r("a", 2000) + "\n\n" + r("[a]\n\n", 20000),
		"many footnotes":           lines(4000, func(i int) string { return fmt.Sprintf("x[^%d]\n\n[^%d]: n", i, i) }),
		"many fences":              r("```\n", 30000),
		"many links":               r("[a](javascript:x) [b](https://example.com) ", 3000),
		"angle brackets":           r("<", 100000),
		"open sequences":           r("<a", 60000),
		"sequences":                r("<!here> <@U1|x> ", 8000),
		"delimiters":               r("*_~ ", 30000),
		"quote lines":              r("&gt; a\n", 20000),
		"code spans":               r("`a ", 40000),
		"adjacent code spans":      r("`a`", 43000),
		"adjacent code mentions":   r("`<@U>`", 18000),
	}
}

// TestHostileInputs converts every input once. The limit is absolute and generous, for a loaded CI runner under the
// race detector: it catches a parser or a scan that hangs, not small regressions.
func TestHostileInputs(t *testing.T) { //nolint:paralleltest // timed: must not compete with parallel tests
	const limit = 60 * time.Second
	for name, body := range hostileBodies() {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			out := mrkdwn.FromMarkdown(body)
			safe(t, out)
			md := mrkdwn.ToMarkdown(body, nil)
			for _, n := range []int{mrkdwn.MinLimit, mrkdwn.MessageLimit} {
				checkSplit(t, body, n, mrkdwn.Split(body, n))
			}
			if took := time.Since(start); took > limit {
				t.Fatalf("took %v (limit %v)", took, limit)
			}
			// Output stays in proportion to the part of the input that is read, plus what a table's cells can add.
			if most := 16*min(len(body), mrkdwn.MaxSource) + 1<<20; len(out) > most || len(md) > most {
				t.Fatalf("%d bytes in, %d and %d bytes out", len(body), len(out), len(md))
			}
		})
	}
}
