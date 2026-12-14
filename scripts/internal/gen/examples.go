package gen

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// renderExamples adds the Examples section of the docs site to files: an
// index page and one page per example module, taken from its README. With no
// examples nothing is generated, which also removes a stale section.
func renderExamples(root string, m *repo.Manifest, files map[string][]byte) error {
	if len(m.Examples) == 0 {
		return nil
	}
	var index []ExamplePage
	for _, dir := range m.Examples {
		readme, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(dir), "README.md"))
		if err != nil {
			return fmt.Errorf("example %s: %w", dir, err)
		}
		pg := ExamplePage{Name: path.Base(dir), Dir: dir, Summary: readmeSummary(readme)}
		index = append(index, pg)
		files[ExamplesDocsDir+"/"+pg.Name+".md"] = ExampleDocsPage(m, pg, readme)
	}
	files[ExamplesDocsDir+"/_index.md"] = ExamplesIndex(index)
	return nil
}

// ExamplePage describes one example project for the docs site.
type ExamplePage struct {
	Name    string // directory name, e.g. "hello"
	Dir     string // slash-separated directory relative to the root, e.g. "examples/hello"
	Summary string // the first paragraph of its README
}

// ExamplesIndex renders the index page of the Examples section.
func ExamplesIndex(pages []ExamplePage) []byte {
	var b bytes.Buffer
	b.WriteString("---\n" + generatedHeader + "\ntitle: Examples\nweight: 15\nsummary: Runnable projects that combine several go-x modules.\n---\n\n")
	b.WriteString("Each example is a small, runnable project in its own Go module under\n")
	b.WriteString("`examples/`. It requires released versions of the go-x modules it uses, like\n")
	b.WriteString("your own project would, and CI builds and tests it. Copy one as a starting point.\n\n")
	b.WriteString("| Example | What it shows |\n| ------- | ------------- |\n")
	for _, pg := range pages {
		fmt.Fprintf(&b, "| [%s](%s.md) | %s |\n", pg.Name, pg.Name, escapeCell(pg.Summary))
	}
	return b.Bytes()
}

// ExampleDocsPage renders the docs page of one example from its README.
func ExampleDocsPage(m *repo.Manifest, pg ExamplePage, readme []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "---\n%s\ntitle: %s\nsummary: %q\n---\n\n", generatedHeader, pg.Name, pg.Summary)
	fmt.Fprintf(&b, "[Source code](%s/tree/main/%s)\n", m.GitHubURL(), pg.Dir)
	if body := readmeBody(readme); len(body) > 0 {
		b.WriteString("\n")
		b.Write(rewriteRelativeLinks(body, m.GitHubURL()+"/blob/main/"+pg.Dir+"/"))
	}
	return b.Bytes()
}

// readmeSummary returns the first paragraph of a README after its title and
// badges, on one line.
func readmeSummary(readme []byte) string {
	var para []string
	for line := range strings.SplitSeq(string(readmeBody(readme)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") {
			if len(para) > 0 {
				break
			}
			continue
		}
		para = append(para, line)
	}
	return strings.Join(para, " ")
}
