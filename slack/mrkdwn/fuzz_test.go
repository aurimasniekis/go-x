package mrkdwn_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/slack/mrkdwn"
)

func seeds() []string {
	return []string{
		"", "# h\n\n**b** *i* ~~s~~ `c` [l](https://x.com)", "> q\n> ```\n> c\n> ```", "- [x] a\n  1. b",
		"| a | b |\n|-|-:|\n| <!here> | 2 |", "```\n<!channel> ```` \n```", "x[^1]\n\n[^1]: <@U1>",
		"[<#C1>](https://x.com/<!here>) ![<!subteam^S1>](u) <!date^1^{date}|x>", "<<!here>> <http://<!here>> <a@b.c>",
		"😀\xff\x00 &amp; &lt; &#60;!here&#62;", "*a\nb* _<https://x.com|y>_ &gt;&gt;&gt; z",
		"text <https://example.com/a/very/long/link|with a label> ```\nsome code that is long enough to cut\n``` &amp;",
	}
}

// FuzzFromMarkdown: no input gives a mention or any other sequence than a link, from FromMarkdown, from Escape, or
// after a trip through ToMarkdown with the input as every name.
func FuzzFromMarkdown(f *testing.F) {
	for _, s := range seeds() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := mrkdwn.FromMarkdown(s)
		if !utf8.ValidString(out) {
			t.Fatalf("invalid UTF-8 from %q", s)
		}
		safe(t, out)
		if esc := mrkdwn.Escape(s); !utf8.ValidString(esc) || strings.ContainsAny(esc, "<>") {
			t.Fatalf("Escape(%q) = %q", s, esc)
		}
		md := mrkdwn.ToMarkdown(s, func(string, string) string { return s })
		if !utf8.ValidString(md) {
			t.Fatalf("invalid UTF-8 from %q", s)
		}
		safe(t, mrkdwn.FromMarkdown(md))
	})
}

// FuzzSplit: Split ends, keeps the limit and the text, and makes no control sequence.
func FuzzSplit(f *testing.F) {
	for _, s := range seeds() {
		for _, limit := range []int{-1, 0, 16, 21, 80} {
			f.Add(s, limit)
		}
	}
	f.Fuzz(func(t *testing.T, s string, limit int) {
		checkSplit(t, s, limit, mrkdwn.Split(s, limit))
	})
}
