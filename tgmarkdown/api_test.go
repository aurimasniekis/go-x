package tgmarkdown_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck,nolintlint // telegram is deprecated (only in the workspace); tgmarkdown moves to telegram/bot in the follow-up move PR
	"github.com/aurimasniekis/go-x/tgmarkdown"
)

func TestUTF16Len(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   string
		want int
	}{
		{"empty", "", 0},
		{"ascii", "abc", 3},
		{"bmp", "é漢", 2},
		{"emoji is a surrogate pair", "😀", 2},
		{"zwj sequence", "👩\u200d💻", 5},
		{"invalid byte is one unit", "a\xffb", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tgmarkdown.UTF16Len(tc.in); got != tc.want {
				t.Fatalf("UTF16Len(%q) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestRenderOffsetsAreUTF16(t *testing.T) {
	t.Parallel()
	m := tgmarkdown.Parse("😀 **bold** 👍🏽 [x](https://example.com)").Render(tgmarkdown.Options{})
	if len(m.Parts) != 1 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	p := m.Parts[0]
	want := []telegram.MessageEntity{
		{Type: "bold", Offset: 3, Length: 4},
		{Type: "text_link", Offset: 13, Length: 1, URL: "https://example.com"},
	}
	if len(p.Entities) != len(want) {
		t.Fatalf("entities %+v", p.Entities)
	}
	for i, e := range want {
		if p.Entities[i] != e {
			t.Errorf("entity %d = %+v, want %+v", i, p.Entities[i], e)
		}
	}
}

func TestLinksHook(t *testing.T) {
	t.Parallel()
	const md = "[keep](https://a.example/x) [rewrite](https://b.example/y) [drop](https://c.example/z) ![img](att:1) <https://a.example/auto>"
	links := func(raw string) (string, bool) {
		switch {
		case strings.HasPrefix(raw, "https://a.example"):
			return raw, true
		case strings.HasPrefix(raw, "https://b.example"):
			return "https://mirror.example/y", true
		case raw == "att:1":
			return "https://files.example/1", true
		case strings.HasPrefix(raw, "https://c.example"):
			return "", true // an empty URL is refused too
		}
		return "", false
	}
	m := tgmarkdown.Parse(md).Render(tgmarkdown.Options{Links: links})
	var urls []string
	for _, e := range m.Parts[0].Entities {
		urls = append(urls, e.URL)
	}
	want := "https://a.example/x https://mirror.example/y https://files.example/1 https://a.example/auto"
	if got := strings.Join(urls, " "); got != want {
		t.Fatalf("urls %q, want %q", got, want)
	}
	if !strings.Contains(m.Parts[0].Text, "drop") {
		t.Fatalf("text of a refused link is lost: %q", m.Parts[0].Text)
	}
	// The default policy refuses att:1 and keeps the three http links.
	d := tgmarkdown.Parse(md).Render(tgmarkdown.Options{})
	if len(d.Parts[0].Entities) != 4 {
		t.Fatalf("default entities %+v", d.Parts[0].Entities)
	}
}

func TestWithLimits(t *testing.T) {
	t.Parallel()
	doc := tgmarkdown.Parse(strings.Repeat("x", 100), tgmarkdown.WithLimits(tgmarkdown.Limits{Source: 10}))
	if !doc.Truncated {
		t.Fatal("not truncated")
	}
	m := doc.Render(tgmarkdown.Options{})
	if !m.Truncated || !strings.HasSuffix(m.Parts[0].Text, "\n\n…") {
		t.Fatalf("message %+v", m)
	}
	deep := tgmarkdown.Parse("> > > > x", tgmarkdown.WithLimits(tgmarkdown.Limits{Depth: 1}))
	q, ok := deep.Blocks[0].(tgmarkdown.Quote)
	if !ok {
		t.Fatalf("blocks %+v", deep.Blocks)
	}
	if _, nested := q.Blocks[0].(tgmarkdown.Quote); nested {
		t.Fatal("quote nested beyond Depth")
	}
}

func TestContinueIsClamped(t *testing.T) {
	t.Parallel()
	o := tgmarkdown.Options{Limit: 64, MaxParts: 1, Continue: strings.Repeat("😀", 100)}
	m := tgmarkdown.Parse(strings.Repeat("word ", 200)).Render(o)
	if !m.Truncated || tgmarkdown.UTF16Len(m.Parts[0].Text) > 64 {
		t.Fatalf("truncated %v, %d units", m.Truncated, tgmarkdown.UTF16Len(m.Parts[0].Text))
	}
}

func TestZeroValues(t *testing.T) {
	t.Parallel()
	var d tgmarkdown.Document
	if m := d.Render(tgmarkdown.Options{}); len(m.Parts) != 0 || m.Truncated {
		t.Fatalf("empty document rendered %+v", m)
	}
	if got := tgmarkdown.FromEntities("", nil); got != "" {
		t.Fatalf("FromEntities = %q", got)
	}
}
