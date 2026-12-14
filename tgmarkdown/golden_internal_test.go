package tgmarkdown

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck,nolintlint // telegram is deprecated (only in the workspace); tgmarkdown moves to telegram/bot in the follow-up move PR
)

var update = flag.Bool("update", false, "rewrite testdata/golden/*.json")

type goldenEntity struct {
	telegram.MessageEntity
	Covers string `json:"covers"`
}

type goldenPart struct {
	Text       string         `json:"text"`
	Entities   []goldenEntity `json:"entities"`
	CodeBlocks []int          `json:"code_blocks,omitempty"`
}

type golden struct {
	Parts []goldenPart `json:"parts"`
	// Markdown is part 1 converted back with FromEntities (the inbound direction).
	Markdown string `json:"markdown"`
}

// TestGoldens renders every testdata/golden/*.md to entities and back to Markdown, and compares the result with the
// .json next to it. Run with -update to rewrite them, then review the diff.
func TestGoldens(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("testdata/golden/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no goldens: %v", err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			t.Parallel()
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			o := Options{Links: attachmentLinks}
			msg := Parse(string(src)).Render(o)
			if err := validateMessage(msg, o); err != nil {
				t.Fatal(err)
			}
			var g golden
			for _, p := range msg.Parts {
				gp := goldenPart{Text: p.Text, CodeBlocks: p.CodeBlocks, Entities: []goldenEntity{}}
				for _, e := range p.Entities {
					gp.Entities = append(gp.Entities, goldenEntity{MessageEntity: e, Covers: entityText(p, e)})
				}
				g.Parts = append(g.Parts, gp)
			}
			if len(msg.Parts) > 0 {
				g.Markdown = FromEntities(msg.Parts[0].Text, msg.Parts[0].Entities)
			}
			var got bytes.Buffer
			enc := json.NewEncoder(&got)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			if err := enc.Encode(g); err != nil {
				t.Fatal(err)
			}
			want := strings.TrimSuffix(f, ".md") + ".json"
			if *update {
				if err := os.WriteFile(want, got.Bytes(), 0o600); err != nil {
					t.Fatal(err)
				}
				return
			}
			exp, err := os.ReadFile(want)
			if err != nil {
				t.Fatalf("%v (run go test -update)", err)
			}
			if !bytes.Equal(exp, got.Bytes()) {
				t.Errorf("%s differs from the rendering (run go test -update and review the diff):\n%s", want, got.String())
			}
		})
	}
}

// attachmentLinks maps an attachment reference to a URL and otherwise applies the default policy.
func attachmentLinks(raw string) (string, bool) {
	if id, ok := strings.CutPrefix(raw, "spaceman://attachment/"); ok && strings.HasPrefix(id, "att_") && len(id) == 30 {
		return "https://files.example.com/" + id, true
	}
	return AllowedURL(raw)
}
