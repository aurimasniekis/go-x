package markdown

import (
	"strings"
	"testing"

	gast "github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
)

// nbsp is a no-break space: blank for strings.TrimSpace, not for Markdown.
const nbsp = "\xc2\xa0"

// stats is what a body made goldmark build.
type stats struct {
	// cells are table cells, depth the nesting of lists, quotes and footnotes.
	cells, depth int
	// inlines are the links, images, emphasis and strikethrough nodes.
	inlines int
}

func parseStats(body string, lim Limits) stats {
	lim = lim.withDefaults()
	src, _ := sanitize(body, lim)
	var s stats
	depth := 0
	_ = gast.Walk(parse([]byte(src), lim), func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		switch n.(type) {
		case *gast.List, *gast.Blockquote, *east.Footnote:
			if entering {
				depth++
				s.depth = max(s.depth, depth)
			} else {
				depth--
			}
		case *east.TableCell:
			if entering {
				s.cells++
			}
		case *gast.Link, *gast.Image, *gast.Emphasis, *east.Strikethrough:
			if entering {
				s.inlines++
			}
		}
		return gast.WalkContinue, nil
	})
	return s
}

// parsedNotes returns the number of footnote definitions the block parser accepted: goldmark drops the ones that
// nothing refers to from its result.
func parsedNotes(body string) int {
	pc := parser.NewContext()
	b := &bounds{lim: Limits{}.withDefaults()}
	pc.Set(boundsKey, b)
	parseContext([]byte(body), pc)
	return b.footnotes
}

// ticks writes § as a backtick, which a raw string cannot hold.
func ticks(s string) string { return strings.ReplaceAll(s, "§", "`") }

func table(cols, rows int, row string) string {
	return strings.Repeat("|a", cols) + "|\n" + strings.Repeat("|-", cols) + "|\n" + strings.Repeat(row+"\n", rows)
}

// TestBoundsAfterFences checks every limit after text whose fences are easy to misread. What follows is outside all
// of them.
func TestBoundsAfterFences(t *testing.T) {
	t.Parallel()
	for name, prefix := range map[string]string{
		"none":                        "",
		"closed fence":                "§§§\nx\n§§§\n",
		"indented by four":            "    §§§\n",
		"indented by a tab":           "\t§§§\n",
		"tildes indented by four":     "    ~~~\n",
		"paragraph continuation":      "a\n    §§§\n",
		"backtick in the info":        "§§§ a§b\n",
		"fence in a list item":        "- §§§\n  x\n  §§§\n\nend\n",
		"fence ended by its item":     "> a\n\n- b\n  §§§\n  c\n\nend\n",
		"fence ended by its quote":    "> §§§\n> c\n\nend\n",
		"closer indented by four":     "§§§\nx\n    §§§\n§§§\n",
		"closer and a no-break space": "§§§\nx\n§§§" + nbsp + "\n§§§\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prefix := ticks(prefix) + "\n"
			if got := parseStats(prefix+table(100, 100, "x"), Limits{}).cells; got != 0 {
				t.Errorf("%d table cells, want 0", got)
			}
			if got := parseStats(prefix+strings.Repeat(">", 1000)+" x", Limits{}).depth; got != 16 {
				t.Errorf("quotes nest %d deep, want 16", got)
			}
			if got := parseStats(prefix+strings.Repeat("[a](u) ", 300), Limits{}).inlines; got != 0 {
				t.Errorf("%d links, want 0", got)
			}
			if got := parseStats(prefix+strings.Repeat("*a* ", 300), Limits{}).inlines; got != 0 {
				t.Errorf("%d emphasis nodes, want 0", got)
			}
			if got := parsedNotes(prefix + strings.Repeat("[^1]: n\n\n", 300)); got != 256 {
				t.Errorf("%d footnote definitions, want 256", got)
			}
		})
	}
}

func TestTableCells(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		lim        Limits
		want       int
	}{
		{"ordinary", table(3, 2, "|x|y|z|"), Limits{}, 9},
		{"short rows", table(3, 2, "x"), Limits{}, 9},
		{"no outer pipes", "a|b\n-|-\n" + strings.Repeat("x|y\n", 3), Limits{}, 8},
		{"many full rows", table(2, 5000, "|x|y|"), Limits{}, 10002},
		{"at the limit", table(5, 10, "x"), Limits{Cells: 40}, 55},
		{"over the limit", table(5, 11, "x"), Limits{Cells: 40}, 0},
		{"limit of the whole body", strings.Repeat(table(5, 4, "x")+"\n", 4), Limits{Cells: 40}, 50},
		{"wide and short rows", table(300, 300, "x"), Limits{}, 0},
		{"empty rows", table(300, 300, "|"), Limits{}, 0},
		{"after a paragraph line", "text\n" + table(300, 300, "x"), Limits{}, 0},
		{"in a quote", "> " + strings.ReplaceAll(table(300, 300, "x"), "\n", "\n> "), Limits{}, 0},
		{"in a list item", "- " + strings.ReplaceAll(table(300, 300, "x"), "\n", "\n  "), Limits{}, 0},
		{"after a no-break space line", table(300, 1, nbsp) + strings.Repeat("x\n", 300), Limits{}, 0},
		{"after a row that is no delimiter row", "a\n|--|- -|\n" + table(300, 300, "x"), Limits{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := parseStats(tc.body, tc.lim).cells; got != tc.want {
				t.Fatalf("%d cells, want %d", got, tc.want)
			}
		})
	}
}

func TestTableOverTheLimitIsText(t *testing.T) {
	t.Parallel()
	lim := WithLimits(Limits{Cells: 1})
	if _, ok := Parse("|a|b|\n|-|-|\nx", lim).Blocks[0].(Table); !ok {
		t.Fatal("a table within the limit is not a table")
	}
	doc := Parse("|a|b|c|\n|-|-|-|\nx", lim)
	if got := doc.Render(Options{}).Parts[0].Text; got != "|a|b|c| |-|-|-| x" {
		t.Fatalf("text = %q", got)
	}
}

func TestNestingBounds(t *testing.T) {
	t.Parallel()
	var byIndent, byTabs, byLine strings.Builder
	for i := range 200 {
		byIndent.WriteString(strings.Repeat("  ", i) + "- x\n")
		byTabs.WriteString(strings.Repeat("\t", i) + "1. x\n")
		byLine.WriteString(strings.Repeat(">", i+1) + " x\n")
	}
	for _, tc := range []struct {
		name, body string
		lim        Limits
		want       int
	}{
		{"quotes on a line", strings.Repeat("> ", 1000) + "x", Limits{}, 16},
		{"items on a line", strings.Repeat("- ", 1000) + "x", Limits{}, 16},
		{"mixed on a line", strings.Repeat("- > 1. ", 300) + "x", Limits{}, 16},
		{"markers limit", strings.Repeat("> ", 10) + "x", Limits{Markers: 3}, 3},
		{"items by indentation", byIndent.String(), Limits{}, 33},
		{"items by tabs", byTabs.String(), Limits{}, 17},
		{"indent limit", byIndent.String(), Limits{Indent: 6}, 4},
		{"a quote more on every line", byLine.String(), Limits{}, 65},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := parseStats(tc.body, tc.lim).depth; got != tc.want {
				t.Fatalf("depth %d, want %d", got, tc.want)
			}
		})
	}
}

// The inline limits count goldmark's own block, whatever its code spans and autolinks look like.
func TestInlineBounds(t *testing.T) {
	t.Parallel()
	links, stars := strings.Repeat("[a](u) ", 300), strings.Repeat("*a* ", 300)
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"links at the limit", strings.Repeat("[a](u) ", 256), 256},
		{"links", links, 0},
		{"reference links", "[a]: u\n\n" + strings.Repeat("[a] ", 300), 0},
		{"images", strings.Repeat("![a](u) ", 300), 0},
		{"links between backticks of other blocks", "# §\n" + links + "\n# §", 0},
		{"links after a backtick in an autolink", "<http://a.b/§> " + links + " §", 0},
		{"links in a quote", "> " + links, 0},
		{"links in a table cell", "|a|\n|-|\n|" + links + "|", 0},
		{"links in a heading", "# " + links, 0},
		{"emphasis at the limit", strings.Repeat("*a* ", 128), 128},
		{"emphasis", stars, 0},
		{"emphasis between backticks of other blocks", "# §\n" + stars + "\n# §", 0},
		{"emphasis after a backtick in an autolink", "<http://a.b/§> " + stars + " §", 0},
		{"strikethrough", strings.Repeat("~~a~~ ", 100), 0},
		{"separate items", strings.Repeat("- *a* [b](u)\n", 300), 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := parseStats(ticks(tc.body), Limits{}).inlines; got != tc.want {
				t.Fatalf("%d inline nodes, want %d", got, tc.want)
			}
		})
	}
}

func TestInlineOverTheLimitIsText(t *testing.T) {
	t.Parallel()
	lim := WithLimits(Limits{Delimiters: 4, Brackets: 2})
	for _, body := range []string{"*a* **b** _c_", "[a](u) [b] ![c](d)"} {
		if got := Parse(body, lim).Render(Options{}).Parts[0]; got.Text != body || len(got.Entities) != 0 {
			t.Errorf("%q became %+v", body, got)
		}
	}
}

// Code is never changed, whatever holds the fence.
func TestCodeIsVerbatim(t *testing.T) {
	t.Parallel()
	code := strings.Repeat("*p [q] ", 300) + strings.Repeat(" ", 100) + strings.Repeat("> ", 40) + "[^1]: x"
	for _, body := range []string{
		"- §§§\n  " + code + "\n  §§§",
		"> §§§\n> " + code + "\n> §§§",
		"1. a\n\n   ~~~\n   " + code + "\n   ~~~",
		"    " + code,
	} {
		got := Parse(ticks(body)).CodeBlocks()
		if len(got) != 1 || got[0].Text != code {
			t.Errorf("%.20q: code changed: %.60q", body, got)
		}
	}
}

// A footnote definition over the limit is text, not a link reference definition, which would hide it.
func TestFootnoteOverTheLimitIsText(t *testing.T) {
	t.Parallel()
	doc := Parse("a[^1]\n\n[^1]: one\n\n[^2]: two\n\nb\n[^3]: three", WithLimits(Limits{Footnotes: 1}))
	got := doc.Render(Options{}).Parts[0].Text
	if !strings.Contains(got, "[^2]: two") || !strings.Contains(got, "[^3]: three") {
		t.Fatalf("text = %q", got)
	}
}
