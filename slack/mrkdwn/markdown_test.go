package mrkdwn_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"

	"github.com/aurimasniekis/go-x/slack/mrkdwn"
)

// outline parses md as a Markdown renderer would and returns the links, HTML and blocks in it.
func outline(md string, ext ...goldmark.Extender) (links, html, blocks []string) {
	src := []byte(md)
	doc := goldmark.New(goldmark.WithExtensions(ext...)).Parser().Parse(text.NewReader(src))
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if !entering {
			return gast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *gast.Link:
			links = append(links, string(n.Destination))
		case *gast.Image:
			links = append(links, string(n.Destination))
		case *gast.AutoLink:
			links = append(links, string(n.URL(src)))
		case *gast.RawHTML, *gast.HTMLBlock:
			html = append(html, n.Kind().String())
		case *gast.Heading, *gast.ThematicBreak, *gast.CodeBlock, *gast.FencedCodeBlock, *gast.List:
			blocks = append(blocks, n.Kind().String())
		}
		return gast.WalkContinue, nil
	})
	return links, html, blocks
}

func TestToMarkdownCodeSpans(t *testing.T) {
	t.Parallel()
	hostile := "a`[x](javascript:z)<img src=x>"
	for _, in := range []string{
		"`<>``[x](javascript:z)`",
		"`<!date^1^f>``[x](javascript:z)`",
		"`a``<@U1>`",
		"`<>` `<@U1>`",
		"```\n<@U1>\n```",
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			md := mrkdwn.ToMarkdown(in, func(string, string) string { return hostile })
			for _, md := range []string{md, mrkdwn.ToMarkdown(mrkdwn.FromMarkdown(md), nil)} {
				if links, html, _ := outline(md, extension.GFM); len(links)+len(html) > 0 {
					t.Errorf("%q has %v %v", md, links, html)
				}
			}
		})
	}
}

func TestToMarkdownBlockStarts(t *testing.T) {
	t.Parallel()
	for in, list := range map[string]int{
		"<!foo|# Big>": 0, "<#C1>": 0, "<!foo|- item>": 0, "<!foo|--->": 0, "a\n<!foo|===>": 0,
		"<javascript:x|    code>": 0, "a\n<!foo|:-->": 0, "_<!foo| x>_": 0,
		"• # h": 1, "•     x": 1, "• <!foo|- item>": 1, "1. <#C1>": 1, "• <!date^1^f>": 0,
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			md := mrkdwn.ToMarkdown(in, func(string, string) string { return "# Big" })
			_, _, blocks := outline(md, extension.GFM)
			if len(blocks) != list || list == 1 && blocks[0] != "List" {
				t.Errorf("%q has %v", md, blocks)
			}
		})
	}
}

func TestToMarkdownNameURLs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"x https://evil.example", "HTTP://evil.example", "www.evil.example", "WWW.evil.example", "a@evil.example",
		"mailto:a@evil.example", "ftp://evil.example",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			md := mrkdwn.ToMarkdown("<@U1> `<@U1>`", func(string, string) string { return name })
			if links, _, _ := outline(md, extension.GFM); len(links) > 0 {
				t.Errorf("%q links %v", md, links)
			}
		})
	}
}

func TestToMarkdownNameBudget(t *testing.T) {
	t.Parallel()
	calls := 0
	md := mrkdwn.ToMarkdown(strings.Repeat("<@U>", 30000), func(string, string) string {
		calls++
		return strings.Repeat("*", 1<<20)
	})
	if len(md) > 1<<20 || calls > mrkdwn.MaxSource/200+1 {
		t.Errorf("%d bytes, %d calls", len(md), calls)
	}
}

// TestFromMarkdownCodeInList: the delimiter cap leaves code as it is.
func TestFromMarkdownCodeInList(t *testing.T) {
	t.Parallel()
	code := strings.Repeat("*p ", 300)
	if got := mrkdwn.FromMarkdown("- ```\n  " + code + "\n  ```"); !strings.Contains(got, code) || strings.Contains(got, `\*`) {
		t.Errorf("got %.60q", got)
	}
}

// TestFromMarkdownRepeatedTarget: a refused target shown in place of an empty label counts against the budget.
func TestFromMarkdownRepeatedTarget(t *testing.T) {
	t.Parallel()
	got := mrkdwn.FromMarkdown("[a]: javascript:" + strings.Repeat("x", 2000) + "\n\n" + strings.Repeat("[][a] ", 10000))
	if len(got) > 5*mrkdwn.MaxSource {
		t.Errorf("%d bytes", len(got))
	}
}

func TestSplitSpacesAtCut(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("a", 40)
	for in, want := range map[string]string{
		a + " pad pad":       "pad pad",
		a + "  \n    • item": "    • item",
	} {
		if got := mrkdwn.Split(in, 40); len(got) != 2 || got[1] != want {
			t.Errorf("Split(%q) = %q", in, got)
		}
	}
}

// FuzzToMarkdown: whatever the message and the names are, the Markdown has no HTML, no image, no link of another
// scheme than the allowed ones, no link that a name made and no mention.
func FuzzToMarkdown(f *testing.F) {
	for _, s := range seeds() {
		f.Add(s, "a`[x](javascript:z)<img src=x>")
	}
	f.Add("`<>``[x](javascript:z)` <https://example.com|<@U1>>", "# <!here> [y](https://evil.example)")
	f.Fuzz(func(t *testing.T, s, name string) {
		md := mrkdwn.ToMarkdown(s, func(string, string) string { return name })
		if !utf8.ValidString(md) {
			t.Fatalf("invalid UTF-8 from %q and %q", s, name)
		}
		// Without the linkifier: a bare URL of the message is its own text.
		links, html, _ := outline(md, extension.Table, extension.Strikethrough)
		plain, _, _ := outline(mrkdwn.ToMarkdown(s, func(string, string) string { return "x" }),
			extension.Table, extension.Strikethrough)
		if len(html) > 0 || strings.Join(links, " ") != strings.Join(plain, " ") {
			t.Fatalf("%q and %q: %q has %q %v", s, name, md, links, html)
		}
		for _, l := range links {
			scheme, _, _ := strings.Cut(strings.ToLower(l), ":")
			if scheme != "http" && scheme != "https" && scheme != "mailto" && !strings.Contains(l, "@") {
				t.Fatalf("%q and %q: link %q", s, name, l)
			}
		}
		safe(t, mrkdwn.FromMarkdown(md))
	})
}
