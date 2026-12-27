package mrkdwn_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/slack/mrkdwn"
)

func names(kind, id string) string {
	return map[string]string{"user U1": "alice", "channel C1": "general", "usergroup S1": "oncall"}[kind+" "+id]
}

func TestToMarkdown(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"user", "hi <@U1>", "hi @alice"},
		{"unknown user", "<@U2> <@U3|bob>", "@U2 @bob"},
		{"channel", "<#C1|old> <#C2|random> <#C3>", "#general #random #C3"},
		{"user group", "<!subteam^S1> <!subteam^S2|@dev>", "@oncall @dev"},
		{"special mentions", "<!here> <!channel> <!everyone|everyone>", "@here @channel @everyone"},
		{"date", "<!date^1700000000^{date}|Nov 14>", "Nov 14"},
		{"date with link", "<!date^1700000000^{date}^https://example.com|Nov 14>", "[Nov 14](https://example.com)"},
		{"date with link and no fallback", "<!date^1^{date}^https://example.com>", "<https://example.com>"},
		{"date with refused link", "<!date^1^{date}^javascript:x|Nov 14>", "Nov 14"},
		{"other command", "<!foo|bar> <!baz>", "bar !baz"},
		{"link", "<https://example.com/a|text>", "[text](https://example.com/a)"},
		{"bare link", "<https://example.com>", "<https://example.com>"},
		{"label same as target", "<https://example.com|https://example.com>", "<https://example.com>"},
		{"link with ampersand", "<https://example.com/?a=1&amp;b=2|q>", "[q](https://example.com/?a=1\\&b=2)"},
		{"link with parentheses", "<https://example.com/x_(y)|w>", "[w](<https://example.com/x_(y)>)"},
		{"styled label", "<https://example.com|*b* [x]>", "[**b** \\[x\\]](https://example.com)"},
		{"refused link", "<javascript:alert(1)|click> <slack://open>", "click \\<slack://open\\>"},
		{"unterminated", "a < b <!here", "a \\< b \\<!here"},
		{"bold italic strike", "*b* _i_ ~s~", "**b** *i* ~~s~~"},
		{"nested styles", "*_x_*", "***x***"},
		{"punctuation around", "(*b*), *c*.", "(**b**), **c**."},
		{"intraword is literal", "a*b*c snake_case_name", "a\\*b\\*c snake\\_case\\_name"},
		{"spaced is literal", "2 * 3 * 4", "2 \\* 3 \\* 4"},
		{"unpaired", "*a _b", "\\*a \\_b"},
		{"style around mention", "*<@U1>*", "**@alice**"},
		{"escapes", "a &lt;b&gt; &amp;amp;", "a \\<b\\> \\&amp;"},
		{"inline code", "`a &lt; *b*` `<@U1>`", "`a < *b*` `@alice`"},
		{"code block", "```\nif a &lt; b\n<https://example.com|example.com> <#C1>\n```", "```\nif a < b\nexample.com #general\n```"},
		{"code block inline", "see ```x``` now", "see\n\n```\nx\n```\nnow"},
		{"code block with backticks", "```\na``b\n```", "```\na``b\n```"},
		{"empty code block", "a``````b", "a\\\nb"},
		{"unpaired fence", "```x", "\\`\\`\\`x"},
		{"line breaks", "a\nb\n\nc", "a\\\nb\n\nc"},
		{"quote", "&gt; a\n&gt; b\nc", "> a\\\n> b\n\nc"},
		{"list in quote", "&gt; • a\n&gt; b", "> - a\n>\n> b"},
		{"raw quote mark", "> a", "> a"},
		{"quote of the rest", "x\n&gt;&gt;&gt; a\nb", "x\n> a\\\n> b"},
		{"bullets", "• a\n• b\n    ◦ c", "- a\n- b\n    - c"},
		{"ordered", "intro\n1. a\n2. b\nafter", "intro\n\n1. a\n2. b\n\nafter"},
		{"heading marks", "# a", "\\# a"},
		{"rule and setext", "a\n---\n===", "a\\\n\\---\\\n\\==="},
		{"number at start", "2024) x", "2024\\) x"},
		{"indented text", "a\n\n    b", "a\n\n&#32;&#32;&#32;&#32;b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mrkdwn.ToMarkdown(tc.in, names); got != tc.want {
				t.Errorf("ToMarkdown(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestToMarkdownNilName(t *testing.T) {
	t.Parallel()
	if got, want := mrkdwn.ToMarkdown("<@U1> <#C1|g>", nil), "@U1 #g"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestToMarkdownHostileNames(t *testing.T) {
	t.Parallel()
	hostile := []string{
		"<!channel>", "<@U999>", "x> <!here", "[a](javascript:alert(1))", "`code", "```\nfence", "a\n\n<!here>",
		"*b*", "&lt;!here&gt;", "| a |\n|-|", "![i](https://example.com)", "\x00\xff", strings.Repeat("n", 10000),
	}
	in := "<@U1> <#C1> <!subteam^S1>\n`<@U1>`\n```\n<@U1>\n```\n<https://example.com|<@U1>>"
	for _, h := range hostile {
		md := mrkdwn.ToMarkdown(in, func(string, string) string { return h })
		safe(t, mrkdwn.FromMarkdown(md))
		if len(md) > 5000 {
			t.Errorf("name %.20q: %d bytes", h, len(md))
		}
	}
	got := mrkdwn.ToMarkdown("<@U1>", func(string, string) string { return "a\n# <b>" })
	if want := "@a # \\<b\\>"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLinkRoundTrip(t *testing.T) {
	t.Parallel()
	for _, link := range []string{
		"<https://example.com>",
		"<https://example.com/a/b?c=1&amp;d=2#e|label>",
		"<https://example.com/?x=1&amp;copy;=2|ref>",
		"<https://en.wikipedia.org/wiki/A_(b)|A (b)>",
		"<https://example.com/a%20b|a *b*>",
		"<http://example.com/snake_case_x|snake_case_x>",
		"<mailto:a@example.com|write>",
		"<mailto:a@example.com>",
		"<https://example.com|a &lt;b&gt; [c] | d>",
	} {
		t.Run(link, func(t *testing.T) {
			t.Parallel()
			md := mrkdwn.ToMarkdown(link, nil)
			if got := mrkdwn.FromMarkdown(md); got != link {
				t.Errorf("%q -> %q -> %q", link, md, got)
			}
		})
	}
	for _, md := range []string{"[label](https://example.com/p?q=1&r=2)", "<https://example.com>"} {
		t.Run(md, func(t *testing.T) {
			t.Parallel()
			out := mrkdwn.FromMarkdown(md)
			if got := mrkdwn.FromMarkdown(mrkdwn.ToMarkdown(out, nil)); got != out {
				t.Errorf("%q -> %q -> %q", md, out, got)
			}
		})
	}
}
