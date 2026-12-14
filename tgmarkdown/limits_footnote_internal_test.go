package tgmarkdown

import (
	"fmt"
	"strings"
	"testing"
)

func TestFootnoteLimit(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for i := range 5 {
		fmt.Fprintf(&b, "x[^%d]\n\n[^%d]: note %d\n\n", i, i, i)
	}
	body := b.String()
	tests := []struct {
		name      string
		limit     int
		footnotes int
	}{
		{"under the limit", 10, 5},
		{"at the limit", 5, 5},
		{"over the limit", 2, 2},
		{"default", 0, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := Parse(body, WithLimits(Limits{Footnotes: tt.limit}))
			if got := len(doc.Footnotes); got != tt.footnotes {
				t.Fatalf("footnotes = %d, want %d", got, tt.footnotes)
			}
		})
	}
}

func TestFootnoteLimitKeepsTextOfEscapedDefinitions(t *testing.T) {
	t.Parallel()
	doc := Parse("a[^1]\n\n[^1]: one\n\n[^2]: two\n", WithLimits(Limits{Footnotes: 1}))
	if len(doc.Footnotes) != 1 {
		t.Fatalf("footnotes = %d, want 1", len(doc.Footnotes))
	}
	m := doc.Render(Options{})
	if got := m.Parts[0].Text; !strings.Contains(got, "[^2]: two") {
		t.Fatalf("escaped definition lost its text: %q", got)
	}
}

func TestTextNodesMerge(t *testing.T) {
	t.Parallel()
	doc := Parse("*a\n*b\nc  \nd")
	p, ok := doc.Blocks[0].(Paragraph)
	if !ok || len(p.Inlines) != 3 {
		t.Fatalf("blocks = %#v", doc.Blocks)
	}
	if p.Inlines[0] != Text("*a *b c") || p.Inlines[1] != (Break{}) || p.Inlines[2] != Text("d") {
		t.Fatalf("inlines = %#v", p.Inlines)
	}
}
