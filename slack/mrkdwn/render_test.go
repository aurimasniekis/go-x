package mrkdwn_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/slack/mrkdwn"
)

const (
	zwsp  = string(rune(0x200b))
	fence = "```"
)

func TestFromMarkdown(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, md, want string }{
		{"empty", "", ""},
		{"only spaces", " \n\n ", ""},
		{"bold", "**b** __c__", "*b* *c*"},
		{"italic", "*i* _j_", "_i_ _j_"},
		{"bold italic", "***x***", "_*x*_"},
		{"nested same style", "**a __b__ c**", "*a b c*"},
		{"strike", "~~s~~", "~s~"},
		{"style across lines", "**a\\\nb**", "*a*\n*b*"},
		{"inline code", "a `x < y && z` b", "a `x &lt; y &amp;&amp; z` b"},
		{"code with backtick", "`` a`b ``", "a`b"},
		{"fenced code", "```go\nif a < b {\n}\n```", "```\nif a &lt; b {\n}\n```"},
		{"indented code", "    x > y", "```\nx &gt; y\n```"},
		{"empty code", "```\n```", ""},
		{"fence inside code", "~~~\n```\n~~~", "```\n``" + zwsp + "`\n```"},
		{"backticks in text", "\\`\\`\\`not code", "``" + zwsp + "`not code"},
		{"heading", "# Title\n\n### a **b** c", "*Title*\n\n*a b c*"},
		{"paragraphs and soft break", "a\nb\n\nc", "a b\n\nc"},
		{"hard break", "a  \nb", "a\nb"},
		{"link", "[text](https://example.com/p)", "<https://example.com/p|text>"},
		{"link with query", "[q](https://example.com/?a=1&b=2)", "<https://example.com/?a=1&amp;b=2|q>"},
		{"link same as label", "[https://example.com](https://example.com)", "<https://example.com>"},
		{"styled label", "**[*a*](https://example.com)**", "*<https://example.com|_a_>*"},
		{"empty label", "[](https://example.com)", "<https://example.com>"},
		{"autolink", "<https://example.com/a>", "<https://example.com/a>"},
		{"bare www", "see www.example.com", "see <http://www.example.com|www.example.com>"},
		{"email", "<a@example.com>", "<mailto:a@example.com|a@example.com>"},
		{"mailto", "[mail](mailto:a@example.com)", "<mailto:a@example.com|mail>"},
		{"refused scheme", "[x](javascript:alert(1)) [y](slack://open) [z](/relative)", "x y z"},
		{"refused user info", "[x](https://user@example.com)", "x"},
		{"refused without label", "[](file:///etc)", "file:///etc"},
		{"encoded target", "[x](<https://example.com/a|b c>)", "<https://example.com/a%7Cb%20c|x>"},
		{"encoded control characters", "[x](https://example.com/&#10;&lt;&gt;)", "<https://example.com/%0A%3C%3E|x>"},
		{"image", "![alt](https://example.com/i.png)", "<https://example.com/i.png|🖼 alt>"},
		{"refused image", "![alt](data:x)", "🖼 alt"},
		{"image in link", "[![a](https://example.com/i.png)](https://example.com)", "<https://example.com|🖼 a>"},
		{"bullet list", "- a\n- b\n  - c", "• a\n• b\n    • c"},
		{"ordered list", "3. a\n4. b", "3. a\n4. b"},
		{"tasks", "- [ ] a\n- [x] b", "• ☐ a\n• ☑ b"},
		{"loose list", "- a\n\n- b", "• a\n\n• b"},
		{"code in list", "- a\n\n  ```\n  c\n  ```", "• a\n\n```\nc\n```"},
		{"quote", "> a\n>\n> b", "> a\n>\n> b"},
		{"nested quote", "> > a", "> a"},
		{"list in quote", "> - a\n>   - b", "> • a\n>     • b"},
		{"code in quote", "> a\n>\n> ```\n> c\n> ```", "> a\n\n```\nc\n```"},
		{"literal quote mark", "\\> not a quote", "&gt; not a quote"},
		{"rule", "a\n\n---\n\nb", "a\n\n———\n\nb"},
		{"table", "| a | bb |\n|---|----|\n| [l](https://example.com) | `c` |", "```\na                       | bb\n----------------------- | --\nl (https://example.com) | c\n```"},
		{"table widths count shown characters", "| a | b |\n|-|-|\n| <x> | y |", "```\na   | b\n--- | -\n&lt;x&gt; | y\n```"},
		{"footnote", "x[^n]\n\n[^n]: note", "x[1]\n\n———\n[1] note"},
		{"raw html is text", "<b>x</b><br>", "&lt;b&gt;x&lt;/b&gt;&lt;br&gt;"},
		{"character references", "&amp; &lt; &copy;", "&amp; &lt; ©"},
		{"control characters", "a\x00\x1bb", "ab"},
		{"invalid UTF-8", "a\xffb", "a�b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mrkdwn.FromMarkdown(tc.md); got != tc.want {
				t.Errorf("FromMarkdown(%q)\n got %q\nwant %q", tc.md, got, tc.want)
			}
		})
	}
}

func TestFromMarkdownMaxSource(t *testing.T) {
	t.Parallel()
	got := mrkdwn.FromMarkdown(strings.Repeat("word\n", mrkdwn.MaxSource))
	if !strings.HasSuffix(got, "\n\n…") {
		t.Errorf("no ellipsis: %q", got[len(got)-20:])
	}
	if len(got) > mrkdwn.MaxSource+10 {
		t.Errorf("len = %d", len(got))
	}
}

// A reference definition cannot make a short body into a huge result.
func TestFromMarkdownLinkBudget(t *testing.T) {
	t.Parallel()
	url := "https://example.com/" + strings.Repeat("a", 2000)
	got := mrkdwn.FromMarkdown("[a]: " + url + "\n\n" + strings.Repeat("[a]\n\n", 20000))
	if len(got) > 6*mrkdwn.MaxSource {
		t.Errorf("len = %d", len(got))
	}
	if !strings.HasPrefix(got, "<"+url+"|a>") || !strings.HasSuffix(got, "\n\na") {
		t.Errorf("want links, then text")
	}
}

// A table with too many cells is shown as the text it is, and code is left alone.
func TestFromMarkdownHugeTable(t *testing.T) {
	t.Parallel()
	row := "|" + strings.Repeat("-|", 2000)
	body := strings.Repeat("a|", 2000) + "\n" + row + "\n" + strings.Repeat("x\n", 2000)
	if got := mrkdwn.FromMarkdown(body); strings.Contains(got, fence) {
		t.Errorf("rendered as a table")
	}
	code := fence + "\n" + row + "\n" + strings.Repeat("x\n", 20) + fence
	if got := mrkdwn.FromMarkdown(code); got != code {
		t.Errorf("code changed: %.80q", got)
	}
}

func TestEscape(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"mention", "<@U1> & <!here>", "&lt;@U1&gt; &amp; &lt;!here&gt;"},
		{"already escaped", "&lt;", "&amp;lt;"},
		{"formatting stays", "*a* _b_ @here", "*a* _b_ @here"},
		{"invalid UTF-8", "a\xff<", "a�&lt;"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mrkdwn.Escape(tc.in); got != tc.want {
				t.Errorf("Escape(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// safe fails when s holds a "<" that does not start a link to an allowed scheme.
func safe(tb testing.TB, s string) {
	tb.Helper()
	for _, seq := range []string{"<@", "<#", "<!"} {
		if strings.Contains(s, seq) {
			tb.Fatalf("control sequence %q in %q", seq, s)
		}
	}
	for rest := s; ; {
		i := strings.IndexByte(rest, '<')
		if i < 0 {
			return
		}
		rest = rest[i+1:]
		end := strings.IndexAny(rest, "<>\n")
		if end < 0 || rest[end] != '>' {
			tb.Fatalf("unterminated link in %q", s)
		}
		target, _, _ := strings.Cut(rest[:end], "|")
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") && !strings.HasPrefix(target, "mailto:") {
			tb.Fatalf("link target %q in %q", target, s)
		}
	}
}

// sequences are the control sequences that must never come out of untrusted input.
func sequences() []string {
	return []string{"<@U123>", "<#C123>", "<#C123|general>", "<!here>", "<!channel>", "<!everyone>", "<!subteam^S123>", "<!date^1700000000^{date}|x>"}
}

func TestControlSequencesStayText(t *testing.T) {
	t.Parallel()
	places := map[string]string{
		"text":                 "a %s b",
		"escaped in markdown":  "\\%s",
		"link text":            "[%s](https://example.com)",
		"link target":          "[a](<%s>)",
		"link target part":     "[a](https://example.com/%s)",
		"link target brackets": "[a](<https://example.com/%s>)",
		"link title":           "[a](https://example.com \"%s\")",
		"autolink":             "<https://example.com/%s>",
		"bare link":            "https://example.com/%s",
		"image":                "![%s](https://example.com/%s)",
		"inline code":          "`%s`",
		"code block":           "```\n%s\n```",
		"code language":        "```%s\nx\n```",
		"indented code":        "    %s",
		"heading":              "# %s",
		"quote":                "> %s",
		"list":                 "- %s",
		"table":                "| %s |\n|-|\n| %s |",
		"footnote":             "x[^1]\n\n[^1]: %s",
		"html block":           "<div>\n%s\n</div>",
		"html comment":         "<!-- %s -->",
		"references":           "%s",
	}
	for name, place := range places {
		for _, seq := range sequences() {
			t.Run(name+"/"+seq, func(t *testing.T) {
				t.Parallel()
				in := seq
				if name == "references" {
					in = strings.NewReplacer("<", "&lt;", ">", "&#62;", "!", "&excl;").Replace(seq)
				}
				md := strings.ReplaceAll(place, "%s", in)
				safe(t, mrkdwn.FromMarkdown(md))
				safe(t, mrkdwn.Escape(md))
				for _, part := range mrkdwn.Split(mrkdwn.FromMarkdown(md), mrkdwn.MinLimit) {
					safe(t, part)
				}
			})
		}
	}
}
