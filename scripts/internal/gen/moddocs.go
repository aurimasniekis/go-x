package gen

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/doc"
	"go/doc/comment"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// GuidesDir is the directory inside a module that holds its hand-written
// guides, one Markdown file per page of the module's docs section.
const GuidesDir = "docs"

// examplesPage is the name of the generated examples page in a module's
// docs section; guides may not use it.
const examplesPage = "examples.md"

// ErrBadGuide is returned for a guide that cannot become a docs page.
var ErrBadGuide = errors.New("invalid guide")

// Guide is a hand-written page from a module's docs directory.
type Guide struct {
	File   string // file name, e.g. "ssh.md"
	Title  string // from the front matter
	Weight int    // from the front matter; orders the guides
	Body   []byte // the whole file, front matter included
}

// PackageExamples are the runnable examples of one package.
type PackageExamples struct {
	ImportPath string
	Name       string // package name
	Examples   []Example
}

// Example is one runnable example function.
type Example struct {
	Name   string // the part after "Example", e.g. "Host_Command_ssh"
	Doc    string // its doc comment
	Code   string // the formatted body, without the output comment
	Output string // the expected output, if any
}

// renderModuleDocs adds the docs section of mod to files: the overview from
// its README, the guides from its docs directory and a page of its
// examples.
func renderModuleDocs(root string, m *repo.Manifest, mod repo.Module, files map[string][]byte) error {
	dir := filepath.Join(root, filepath.FromSlash(mod.Name))
	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		return fmt.Errorf("module %s: %w", mod.Name, err)
	}
	guides, err := ReadGuides(filepath.Join(dir, GuidesDir))
	if err != nil {
		return fmt.Errorf("module %s: %w", mod.Name, err)
	}
	examples, err := ReadExamples(dir, m.ImportPath(mod.Name))
	if err != nil {
		return fmt.Errorf("module %s: %w", mod.Name, err)
	}
	section := ModulesDocsDir + "/" + mod.Name
	files[section+"/_index.md"] = DocsPage(m, mod, readme, guides, len(examples) > 0)
	for _, g := range guides {
		files[section+"/"+g.File] = GuidePage(m, mod, g)
	}
	if len(examples) > 0 {
		files[section+"/"+examplesPage] = ExamplesPage(mod, examples)
	}
	return nil
}

// groupPages adds an index page for every directory that groups modules
// without being one (claude for claude/headless), so the docs site can nest
// their sections.
func groupPages(m *repo.Manifest, files map[string][]byte) {
	children := map[string][]repo.Module{}
	for _, mod := range m.Modules {
		for p := path.Dir(mod.Name); p != "."; p = path.Dir(p) {
			children[p] = append(children[p], mod)
		}
	}
	for group, mods := range children {
		if _, isModule := m.Module(group); isModule {
			continue
		}
		var b bytes.Buffer
		fmt.Fprintf(&b, "---\n%s\ntitle: %s\nsummary: %q\n---\n\n", generatedHeader, path.Base(group), "Modules under "+group+"/.")
		b.WriteString("| Module | Tier | Description |\n| ------ | ---- | ----------- |\n")
		for _, mod := range mods {
			rel := strings.TrimPrefix(mod.Name, group+"/")
			fmt.Fprintf(&b, "| [%s](%s/_index.md) | %s | %s |\n", mod.Name, rel, mod.Tier, escapeCell(mod.Description))
		}
		files[ModulesDocsDir+"/"+group+"/_index.md"] = b.Bytes()
	}
}

// ReadGuides reads the guides in dir, sorted by weight, then file name. A missing
// directory means no guides. It returns an error wrapping [ErrBadGuide] for
// a guide without front matter or a title, or one whose name the generator
// uses.
func ReadGuides(dir string) ([]Guide, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read guides: %w", err)
	}
	var guides []Guide
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".md") || strings.EqualFold(name, "README.md") {
			continue
		}
		if name == examplesPage || name == "_index.md" {
			return nil, fmt.Errorf("%w: %s: the name is reserved for a generated page", ErrBadGuide, name)
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read guide: %w", err)
		}
		title, weight, err := frontMatter(body)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrBadGuide, name, err)
		}
		guides = append(guides, Guide{File: name, Title: title, Weight: weight, Body: body})
	}
	slices.SortStableFunc(guides, func(a, b Guide) int { return cmp.Compare(a.Weight, b.Weight) })
	return guides, nil
}

// frontMatter returns the title and weight from YAML front matter. A
// missing weight is 0; one that is not an integer is an error.
func frontMatter(body []byte) (title string, weight int, err error) {
	s := strings.ReplaceAll(string(body), "\r\n", "\n")
	rest, ok := strings.CutPrefix(s, "---\n")
	if !ok {
		return "", 0, errors.New("no front matter")
	}
	fm, _, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return "", 0, errors.New("unterminated front matter")
	}
	for line := range strings.SplitSeq(fm, "\n") {
		if v, ok := strings.CutPrefix(line, "title:"); ok {
			title = strings.Trim(strings.TrimSpace(v), `"'`)
		}
		if v, ok := strings.CutPrefix(line, "weight:"); ok {
			if weight, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
				return "", 0, fmt.Errorf("weight: %w", err)
			}
		}
	}
	if title == "" {
		return "", 0, errors.New("no title in front matter")
	}
	return title, weight, nil
}

// GuidePage renders a guide as a docs page: the guide with the generated
// marker in its front matter and links to the module's files pointed at
// GitHub.
func GuidePage(m *repo.Manifest, mod repo.Module, g Guide) []byte {
	body := strings.ReplaceAll(string(g.Body), "\r\n", "\n")
	body = "---\n" + generatedHeader + "\n" + strings.TrimPrefix(body, "---\n")
	return rewriteModuleLinks([]byte(body), m.GitHubURL()+"/blob/main/"+mod.Name+"/")
}

// rewriteModuleLinks points relative links that leave the guides directory
// (../client.go) at the module's files on GitHub; links to other guides
// stay relative.
func rewriteModuleLinks(body []byte, base string) []byte {
	return replaceLinks(body, func(target string) string {
		if rel, ok := guideFileLink(target); ok {
			return base + rel
		}
		return target
	})
}

// guideFileLink reports whether a relative link in a guide leaves the guides
// directory, and returns its target relative to the module.
func guideFileLink(target string) (string, bool) {
	return strings.CutPrefix(target, "../")
}

// ReadExamples returns the examples of the packages in the module at dir,
// skipping internal packages, testdata, the guides directory and nested
// modules. Packages without examples are left out.
func ReadExamples(dir, importPath string) ([]PackageExamples, error) {
	var out []PackageExamples
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if p != dir {
			if name == "internal" || name == "testdata" || name == GuidesDir || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir
			}
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		pkg, err := packageExamples(p)
		if err != nil {
			return err
		}
		if pkg != nil {
			pkg.ImportPath = path.Join(importPath, filepath.ToSlash(rel))
			out = append(out, *pkg)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read examples: %w", err)
	}
	return out, nil
}

// packageExamples parses the test files in dir and returns their examples,
// or nil when there are none.
func packageExamples(dir string) (*PackageExamples, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	pkg := &PackageExamples{}
	for _, file := range matches {
		f, err := parser.ParseFile(fset, file, nil, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if pkg.Name == "" || !strings.HasSuffix(f.Name.Name, "_test") {
			pkg.Name = strings.TrimSuffix(f.Name.Name, "_test")
		}
		for _, ex := range doc.Examples(f) {
			code, err := exampleCode(fset, f, ex)
			if err != nil {
				return nil, fmt.Errorf("%s: Example%s: %w", file, ex.Name, err)
			}
			pkg.Examples = append(pkg.Examples, Example{Name: ex.Name, Doc: ex.Doc, Code: code, Output: ex.Output})
		}
	}
	if len(pkg.Examples) == 0 {
		return nil, nil //nolint:nilnil // no examples is not an error.
	}
	slices.SortStableFunc(pkg.Examples, func(a, b Example) int { return cmp.Compare(a.Name, b.Name) })
	return pkg, nil
}

// exampleCode formats an example's code with its comments, without the
// braces of its body or its output comment.
func exampleCode(fset *token.FileSet, f *ast.File, ex *doc.Example) (string, error) {
	var b bytes.Buffer
	// Spaces, not gofmt's tabs: the site's Markdown uses spaces in code.
	cfg := printer.Config{Mode: printer.UseSpaces, Tabwidth: 4}
	if err := cfg.Fprint(&b, fset, &printer.CommentedNode{Node: ex.Code, Comments: f.Comments}); err != nil {
		return "", err
	}
	code := b.String()
	if _, isBlock := ex.Code.(*ast.BlockStmt); isBlock {
		code = strings.TrimSuffix(strings.TrimPrefix(code, "{"), "}")
		lines := strings.Split(strings.Trim(code, "\n"), "\n")
		for i, l := range lines {
			lines[i] = strings.TrimPrefix(l, "    ")
		}
		code = strings.Join(lines, "\n")
	}
	lines := strings.Split(code, "\n")
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "// Output:") || strings.HasPrefix(t, "// Unordered output:") {
			lines = lines[:i]
			break
		}
	}
	return strings.TrimRight(strings.Join(lines, "\n"), " \t\n") + "\n", nil
}

// ExampleTitle turns an example name into the identifier it shows, as
// pkg.go.dev does: "Host_Command_ssh" is "Host.Command (ssh)" and "" is
// "Package".
func ExampleTitle(name string) string {
	parts := strings.Split(name, "_")
	suffix := ""
	if n := len(parts); n > 1 && parts[n-1] != "" && unicode.IsLower(rune(parts[n-1][0])) {
		suffix = parts[n-1]
		parts = parts[:n-1]
	}
	title := strings.Join(parts, ".")
	if title == "" {
		title = "Package"
	}
	if suffix != "" {
		title += " (" + suffix + ")"
	}
	return title
}

// exampleAnchor is the pkg.go.dev fragment of an example.
func exampleAnchor(name string) string {
	parts := strings.Split(name, "_")
	if n := len(parts); n > 1 && parts[n-1] != "" && unicode.IsLower(rune(parts[n-1][0])) {
		return "example-" + strings.Join(parts[:n-1], ".") + "-" + parts[n-1]
	}
	if name == "" {
		return "example-package"
	}
	return "example-" + strings.Join(parts, ".")
}

// ExamplesPage renders the examples page of a module.
func ExamplesPage(mod repo.Module, pkgs []PackageExamples) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "---\n%s\ntitle: Examples\nweight: 90\nsummary: %q\n---\n\n", generatedHeader,
		"Runnable examples of "+mod.Name+", taken from its Example functions.")
	b.WriteString("These examples are the module's `Example` functions: they compile and run\n")
	b.WriteString("with the tests, and those with an output section check it.\n")
	for _, pkg := range pkgs {
		p, pr := docPrinter(pkg)
		level := "##"
		if len(pkgs) > 1 {
			fmt.Fprintf(&b, "\n## Package %s\n\n`%s`\n", pkg.Name, pkg.ImportPath)
			level = "###"
		}
		for _, ex := range pkg.Examples {
			parts := []string{level + " " + ExampleTitle(ex.Name)}
			if ex.Doc != "" {
				parts = append(parts, fenceIndentedCode(strings.TrimSpace(string(pr.Markdown(p.Parse(ex.Doc))))))
			}
			if strings.TrimSpace(ex.Code) != "" {
				parts = append(parts, "```go\n"+ex.Code+"```")
			}
			if ex.Output != "" {
				parts = append(parts, "Output:", "```text\n"+strings.TrimRight(ex.Output, "\n")+"\n```")
			}
			parts = append(parts, fmt.Sprintf("[On pkg.go.dev](https://pkg.go.dev/%s#%s)", pkg.ImportPath, exampleAnchor(ex.Name)))
			b.WriteString("\n" + strings.Join(parts, "\n\n") + "\n")
		}
	}
	return b.Bytes()
}

// docPrinter returns a doc comment parser and Markdown printer for the
// examples of pkg. Doc links ([Host.Command], [hostexec.Host]) become
// pkg.go.dev links; links without a package point at pkg itself.
func docPrinter(pkg PackageExamples) (*comment.Parser, *comment.Printer) {
	p := &comment.Parser{
		LookupPackage: func(name string) (string, bool) {
			if name == pkg.Name {
				return pkg.ImportPath, true
			}
			return "", false
		},
		LookupSym: func(string, string) bool { return true },
	}
	pr := &comment.Printer{
		HeadingLevel: 4,
		DocLinkURL: func(link *comment.DocLink) string {
			if link.ImportPath == "" {
				l := *link
				l.ImportPath = pkg.ImportPath
				return l.DefaultURL("https://pkg.go.dev")
			}
			return link.DefaultURL("https://pkg.go.dev")
		},
	}
	return p, pr
}

// fenceIndentedCode turns the tab-indented code blocks that the doc comment
// printer writes into fenced Go blocks with spaces, which the site's
// Markdown rules require.
func fenceIndentedCode(md string) string {
	var out []string
	inCode := false
	for line := range strings.SplitSeq(md, "\n") {
		code, isCode := strings.CutPrefix(line, "\t")
		if line == "" && inCode {
			code, isCode = "", true // a blank line inside a code block
		}
		switch {
		case isCode && !inCode:
			out = append(out, "```go")
			inCode = true
		case !isCode && inCode:
			out = closeFence(out)
			inCode = false
		}
		if isCode {
			line = strings.ReplaceAll(code, "\t", "    ")
		}
		out = append(out, line)
	}
	if inCode {
		out = closeFence(out)
	}
	return strings.Join(out, "\n")
}

// closeFence ends a fenced block, moving trailing blank lines after it.
func closeFence(out []string) []string {
	blanks := 0
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
		blanks++
	}
	out = append(out, "```")
	for range blanks {
		out = append(out, "")
	}
	return out
}
