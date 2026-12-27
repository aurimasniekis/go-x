package mrkdwn

import (
	"strings"
	"testing"

	gast "github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"
)

type shape struct{ cells, links, depth int }

func measure(md string) shape {
	var s shape
	depth := 0
	_ = gast.Walk(parse([]byte(md)), func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if !entering {
			depth--
			return gast.WalkContinue, nil
		}
		depth++
		s.depth = max(s.depth, depth)
		switch n.(type) {
		case *east.TableCell:
			s.cells++
		case *gast.Link:
			s.links++
		}
		return gast.WalkContinue, nil
	})
	return s
}

// TestBoundsAfterBlocks: the limits hold after whatever looks like the start of a code fence but opens none that
// reaches the hostile body.
func TestBoundsAfterBlocks(t *testing.T) {
	t.Parallel()
	prefixes := map[string]string{
		"none":                    "",
		"indented backticks":      "    ```\n",
		"tab and backticks":       "\t```\n",
		"indented tildes":         "    ~~~\n",
		"paragraph continuation":  "a\n    ```\n",
		"backtick in info":        "``` a`b\n",
		"fence in a list item":    "- ```\n  x\n  ```\n\nend\n",
		"fence ended by its item": "> a\n\n- b\n  ```\n  c\n\nend\n",
		"indented closer":         "```\nx\n    ```\n```\n",
		"closer and no-break":     "```\nx\n```" + string(rune(0xa0)) + "\n```\n",
	}
	wide := strings.Repeat("a|", 300) + "\n" + strings.Repeat("-|", 300) + "\n" + strings.Repeat("x\n", 300)
	for name, prefix := range prefixes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if s := measure(prefix + "\n" + wide); s.cells > 0 {
				t.Errorf("%d cells", s.cells)
			}
			brackets := strings.Repeat("[a](", maxBrackets+1) + " [x](https://example.com)"
			if s := measure(prefix + "\n" + brackets); s.links > 0 {
				t.Errorf("%d links", s.links)
			}
			if s := measure(prefix + "\n" + strings.Repeat(">", 1000) + " x"); s.depth > maxMarkers+5 {
				t.Errorf("depth %d", s.depth)
			}
		})
	}
}

func TestBoundsInBlocks(t *testing.T) {
	t.Parallel()
	brackets := strings.Repeat("[a](", maxBrackets+1) + " [x](https://example.com)"
	table := strings.Repeat("a|", 600) + "\n" + strings.Repeat("-|", 600) + "\n"
	tests := []struct{ name, in string }{
		{"no-break space line in a table", table + string(rune(0xa0)) + "\n" + strings.Repeat("x\n", 600)},
		{"backticks in two headings", "# `\n" + brackets + "\n# `"},
		{"backtick in an autolink", "<http://a.b/`> " + brackets + " `"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The autolink is not a Link node.
			if s := measure(tc.in); s.cells > 0 || s.links > 0 {
				t.Errorf("%+v", s)
			}
		})
	}
}
