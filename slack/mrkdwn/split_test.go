package mrkdwn_test

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/slack/mrkdwn"
)

func TestSplit(t *testing.T) {
	t.Parallel()
	long := "<https://example.com/a/long/path|label>"
	tests := []struct {
		name, in string
		limit    int
		want     []string
	}{
		{"empty", "", 20, nil},
		{"blank", " \n\n ", 20, nil},
		{"fits", "a <@U1> b", 20, []string{"a <@U1> b"}},
		{"default limit", strings.Repeat("a", mrkdwn.MessageLimit), 0, []string{strings.Repeat("a", mrkdwn.MessageLimit)}},
		{"small limit is raised", strings.Repeat("a", 20), 1, []string{strings.Repeat("a", 16), "aaaa"}},
		{"paragraph first", "one two\n\nthree\nfour five", 20, []string{"one two", "three\nfour five"}},
		{"line before space", "one two\nthree four five", 20, []string{"one two", "three four five"}},
		{"space", "one two three four five", 16, []string{"one two three", "four five"}},
		{"no break point", strings.Repeat("é", 40), 16, []string{strings.Repeat("é", 16), strings.Repeat("é", 16), strings.Repeat("é", 8)}},
		{"escape is whole", "aaaaaaaaaaaaaa&amp;bbb", 16, []string{"aaaaaaaaaaaaaa", "&amp;bbb"}},
		{"link is whole", "some words " + long + " end", 40, []string{"some words", long, "end"}},
		{"link longer than the limit", long, 20, []string{"&lt;https://example.", "com/a/long/path|labe", "l&gt;"}},
		{"mention is whole", "aaaaaaaaaaaa <!here>", 16, []string{"aaaaaaaaaaaa", "<!here>"}},
		{"block that fits moves whole", "intro text\n```\nabc\ndef\n```", 20, []string{"intro text", "```\nabc\ndef\n```"}},
		{"long block is reopened", "```\nline one\n  line two\nline three\n```", 20, []string{"```\nline one\n```", "```\n  line two\n```", "```\nline three\n```"}},
		{"long line in block", "```\n" + strings.Repeat("x", 20) + "\n```", 16, []string{"```\nxxxxxxxx\n```", "```\nxxxxxxxx\n```", "```\nxxxx\n```"}},
		{"link too long for a block", "```\n<https://a.b>\n```", 16, []string{"```\n&lt;http\n```", "```\ns://a.b\n```", "```\n&gt;\n```"}},
		{"unpaired fence is text", "``` " + strings.Repeat("a ", 10), 16, []string{"``` a a a a a a", "a a a a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := mrkdwn.Split(tc.in, tc.limit)
			if !slices.Equal(got, tc.want) {
				t.Errorf("Split(%q, %d)\n got %q\nwant %q", tc.in, tc.limit, got, tc.want)
			}
			checkSplit(t, tc.in, tc.limit, got)
		})
	}
}

// content is what Split must keep: everything but fences, spaces and line breaks, and the "<" and ">" of a sequence
// that it may turn into text.
func content(s string) string {
	s = strings.NewReplacer("&lt;", "<", "&gt;", ">").Replace(s)
	return strings.NewReplacer("`", "", " ", "", "\n", "").Replace(s)
}

// checkSplit checks Split's promises: the limit, no lost text, whole escapes and no new control sequence.
func checkSplit(tb testing.TB, in string, limit int, parts []string) {
	tb.Helper()
	if limit <= 0 {
		limit = mrkdwn.MessageLimit
	}
	limit = max(limit, mrkdwn.MinLimit)
	var kept strings.Builder
	amps, opens := 0, 0
	for _, p := range parts {
		if n := utf8.RuneCountInString(p); n > limit {
			tb.Fatalf("part of %d characters, limit %d: %q of %q", n, limit, p, in)
		}
		if strings.Trim(p, " \n") == "" {
			tb.Fatalf("blank part of %q", in)
		}
		kept.WriteString(content(p))
		amps += strings.Count(p, "&amp;")
		opens += strings.Count(p, "<")
		for rest := p; ; {
			i := strings.IndexByte(rest, '<')
			if i < 0 {
				break
			}
			rest = rest[i+1:]
			if j := strings.IndexAny(rest, "<>"); j >= 0 && rest[j] == '>' && !strings.Contains(in, "<"+rest[:j+1]) {
				// A cut block gets fences inside nothing: a sequence is never put together.
				tb.Fatalf("new sequence %q from %q", "<"+rest[:j+1], in)
			}
		}
	}
	if got, want := kept.String(), content(in); got != want {
		tb.Fatalf("text lost or changed: %q, want %q (input %q, limit %d)", got, want, in, limit)
	}
	if want := strings.Count(in, "&amp;"); amps != want {
		tb.Fatalf("%d of %d escapes left whole in %q", amps, want, in)
	}
	if opens > strings.Count(in, "<") {
		tb.Fatalf("added \"<\" to %q", in)
	}
}
