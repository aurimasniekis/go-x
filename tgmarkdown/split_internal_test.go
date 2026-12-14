package tgmarkdown

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

func units(s string) int { return len(utf16.Encode([]rune(s))) }

func TestShortBodyIsOnePart(t *testing.T) {
	t.Parallel()
	md := strings.Repeat("a", MessageLimit)
	m := render(t, md, Options{})
	if len(m.Parts) != 1 || units(m.Parts[0].Text) != MessageLimit || m.Truncated {
		t.Fatalf("%d parts, truncated %v", len(m.Parts), m.Truncated)
	}
}

func TestSplitOnBlockBoundaries(t *testing.T) {
	t.Parallel()
	para := strings.Repeat("word ", 150) // 750 units
	var md strings.Builder
	for range 10 {
		md.WriteString(para + "\n\n")
	}
	m := render(t, md.String(), Options{})
	if len(m.Parts) != 2 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	for i, p := range m.Parts {
		// Every part holds whole paragraphs.
		for chunk := range strings.SplitSeq(p.Text, "\n\n") {
			if chunk != strings.TrimSpace(para) {
				t.Fatalf("part %d holds a cut paragraph %q…", i, chunk[:20])
			}
		}
	}
}

func TestSplitPrefersBlocksOverLines(t *testing.T) {
	t.Parallel()
	// A paragraph and then a list too long for the rest of the part: the cut goes between the two (a block boundary in
	// the last three quarters of the window) rather than between list items, and the list then splits on items.
	md := strings.Repeat("x", 1500) + "\n\n" + strings.Repeat("- item line here\n", 300)
	m := render(t, md, Options{})
	if m.Parts[0].Text != strings.Repeat("x", 1500) {
		t.Fatalf("first part ends %q", m.Parts[0].Text[len(m.Parts[0].Text)-20:])
	}
	for _, p := range m.Parts[1:] {
		if !strings.HasPrefix(p.Text, "• item") {
			t.Fatalf("part starts %q", p.Text[:10])
		}
	}
}

func TestSplitCodeBlockContinuesPre(t *testing.T) {
	t.Parallel()
	var code strings.Builder
	for range 600 {
		code.WriteString("fmt.Println(\"line\")\n")
	}
	m := render(t, "```go\n"+code.String()+"```", Options{})
	if len(m.Parts) < 3 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	for i, p := range m.Parts {
		if i == len(m.Parts)-1 && m.Truncated {
			break
		}
		if len(p.Entities) != 1 || p.Entities[0].Type != entPre || p.Entities[0].Language != "go" ||
			p.Entities[0].Offset != 0 || p.Entities[0].Length != units(p.Text) {
			t.Fatalf("part %d entities %+v", i, p.Entities)
		}
		// Cut on line ends.
		if !strings.HasSuffix(p.Text, `fmt.Println("line")`) || !strings.HasPrefix(p.Text, "fmt.") {
			t.Fatalf("part %d cut inside a line", i)
		}
	}
}

func TestSplitWithoutBreaks(t *testing.T) {
	t.Parallel()
	// One unbroken word: the cut is hard, at the limit.
	m := render(t, strings.Repeat("a", MessageLimit*2+10), Options{})
	if len(m.Parts) != 3 || units(m.Parts[0].Text) != MessageLimit || units(m.Parts[1].Text) != MessageLimit {
		t.Fatalf("parts %d", len(m.Parts))
	}
}

func TestSplitNeverCutsSurrogatePairs(t *testing.T) {
	t.Parallel()
	// Emoji are two units each; an odd prefix puts the limit inside a pair.
	for _, prefix := range []string{"", "a", "ab"} {
		md := prefix + strings.Repeat("😀", MessageLimit)
		m := render(t, md, Options{})
		total := 0
		for i, p := range m.Parts {
			if strings.ContainsRune(p.Text, '�') {
				t.Fatalf("part %d holds a broken character", i)
			}
			if i < len(m.Parts)-1 || !m.Truncated {
				total += units(p.Text)
			}
		}
		if !m.Truncated && total != units(md) {
			t.Fatalf("lost text: %d of %d units", total, units(md))
		}
	}
}

func TestSplitEntitiesAcrossTheCut(t *testing.T) {
	t.Parallel()
	md := "**" + strings.TrimSpace(strings.Repeat("bold ", 1200)) + "**"
	m := render(t, md, Options{})
	if len(m.Parts) != 2 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	for i, p := range m.Parts {
		if len(p.Entities) != 1 || p.Entities[0].Type != entBold || p.Entities[0].Offset != 0 || p.Entities[0].Length != units(p.Text) {
			t.Fatalf("part %d entities %+v", i, p.Entities)
		}
	}
}

func TestMaxPartsAndContinuation(t *testing.T) {
	t.Parallel()
	md := strings.Repeat(strings.Repeat("word ", 100)+"\n\n", 100) // ~50k units
	m := render(t, md, Options{Continue: "(more)"})
	if len(m.Parts) != DefaultMaxParts || !m.Truncated {
		t.Fatalf("%d parts, truncated %v", len(m.Parts), m.Truncated)
	}
	last := m.Parts[len(m.Parts)-1]
	if !strings.HasSuffix(last.Text, "\n\n(more)") || units(last.Text) > MessageLimit {
		t.Fatalf("last part ends %q (%d units)", last.Text[len(last.Text)-40:], units(last.Text))
	}
	if m := render(t, md, Options{}); !strings.HasSuffix(m.Parts[len(m.Parts)-1].Text, "\n\n…") {
		t.Fatal("default continuation line missing")
	}
}

func TestMaxPartsExactlyFull(t *testing.T) {
	t.Parallel()
	// The continuation line still fits when the last part is full to the limit.
	md := strings.Repeat("a", MessageLimit*DefaultMaxParts+1)
	m := render(t, md, Options{})
	if !m.Truncated || len(m.Parts) != DefaultMaxParts {
		t.Fatalf("%d parts, truncated %v", len(m.Parts), m.Truncated)
	}
}

func TestTruncatedSourceIsMarked(t *testing.T) {
	t.Parallel()
	md := strings.Repeat("x\n\n", defLimits.Source)
	m := render(t, md, Options{MaxParts: 100, Limit: MessageLimit})
	if !m.Truncated || !strings.HasSuffix(m.Parts[len(m.Parts)-1].Text, "…") {
		t.Fatalf("truncated %v", m.Truncated)
	}
}

func TestCaptionLimit(t *testing.T) {
	t.Parallel()
	o := Options{Limit: CaptionLimit, MaxParts: 1}
	m := render(t, strings.Repeat("caption ", 300), o)
	if len(m.Parts) != 1 || units(m.Parts[0].Text) > CaptionLimit || !m.Truncated {
		t.Fatalf("%d parts, %d units", len(m.Parts), units(m.Parts[0].Text))
	}
}

func TestCodeBlocksFollowTheirPart(t *testing.T) {
	t.Parallel()
	md := "```mermaid\ngraph A\n```\n\n" + strings.Repeat("filler text ", 400) + "\n\n```mermaid\ngraph B\n```"
	m := render(t, md, Options{})
	if len(m.Parts) != 2 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	if !reflect.DeepEqual(m.Parts[0].CodeBlocks, []int{0}) || !reflect.DeepEqual(m.Parts[1].CodeBlocks, []int{1}) {
		t.Fatalf("code blocks %v / %v", m.Parts[0].CodeBlocks, m.Parts[1].CodeBlocks)
	}
	blocks := Parse(md).CodeBlocks()
	if len(blocks) != 2 || blocks[1].Lang != "mermaid" || blocks[1].Text != "graph B" {
		t.Fatalf("CodeBlocks %+v", blocks)
	}
}
