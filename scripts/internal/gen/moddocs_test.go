package gen_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/scripts/internal/gen"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

const exampleTest = `package web_test

import "fmt"

// The package example. It ends in code:
//
//	a := 1
//
//	b := 2
func Example() {
	fmt.Println("hi") // greet
	// Output: hi
}

// Serve starts a server; see [web.Serve].
//
// It blocks. Stop it with:
//
//	if err := s.Close(); err != nil {
//		log.Fatal(err)
//	}
//
// After that it is done.
func ExampleServer_Serve_tls() {
	s := 1
	if s > 0 {
		fmt.Println(s)
	}
}
`

// moduleWithDocs adds a feature module "web" with examples in two
// packages, guides and a nested module "web/api".
func moduleWithDocs(t *testing.T) *repotest.Fixture {
	t.Helper()
	f := repotest.New(t)
	f.AddModule("web", repo.Feature)
	f.AddModule("web/api", repo.Feature)
	f.AddModule("claude/headless", repo.Feature)
	f.Write("web/example_test.go", exampleTest)
	f.Write("web/client/example_test.go", "package client_test\n\nfunc ExampleDial() {}\n")
	f.Write("web/internal/x/example_test.go", "package x_test\n\nfunc ExampleHidden() {}\n")
	f.Write("web/api/example_test.go", "package api_test\n\nfunc ExampleNested() {}\n")
	f.Write("web/docs/tls.md", "---\ntitle: \"Serving TLS\"\nweight: 10\n---\n\nRead [the code](../server.go), not `x[a](../b)`.\n\n```go\nid := ParseID[User](../c)\n```\n")
	f.Write("web/docs/zero.md", "---\ntitle: First steps\nweight: 5\n---\n\nStart here.\n")
	f.Write("web/README.md", "# web\n\nSee [the code](server.go) and `New[T](x)`.\n\n```go\nid, err := ulid.ParseID[User](r.PathValue(\"id\"))\n```\n\n~~~~\n[a](b)\n~~~~\n")
	f.Write("web/docs/README.md", "Guides for the docs site.\n")
	return f
}

func TestModuleDocsGolden(t *testing.T) {
	t.Parallel()
	f := moduleWithDocs(t)
	files, err := gen.Render(f.Root, f.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ golden, path string }{
		{"module_examples.md", "docs/content/modules/web/examples.md"},
		{"module_overview.md", "docs/content/modules/web/_index.md"},
		{"module_group.md", "docs/content/modules/claude/_index.md"},
		{"module_guide.md", "docs/content/modules/web/tls.md"},
	} {
		got, ok := files[tt.path]
		if !ok {
			t.Fatalf("Render() did not produce %s", tt.path)
		}
		golden(t, tt.golden, got)
	}
	for _, p := range []string{"docs/content/modules/web/tls.md", "docs/content/modules/web/api/examples.md"} {
		if _, ok := files[p]; !ok {
			t.Errorf("Render() did not produce %s", p)
		}
	}
	for _, p := range []string{"docs/content/modules/web/README.md", "docs/content/modules/web/api/_index.md/x", "docs/content/modules/claude/headless/examples.md"} {
		if _, ok := files[p]; ok {
			t.Errorf("Render() produced %s", p)
		}
	}
}

func TestReadGuidesErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, file, body string
	}{
		{"reserved examples", "examples.md", "---\ntitle: x\n---\n"},
		{"reserved index", "_index.md", "---\ntitle: x\n---\n"},
		{"no front matter", "a.md", "# A\n"},
		{"unterminated", "a.md", "---\ntitle: x\n"},
		{"no title", "a.md", "---\nweight: 1\n---\n"},
		{"bad weight", "a.md", "---\ntitle: x\nweight: first\n---\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tt.file), []byte(tt.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := gen.ReadGuides(dir); !errors.Is(err, gen.ErrBadGuide) {
				t.Errorf("ReadGuides() error = %v, want ErrBadGuide", err)
			}
		})
	}
	if g, err := gen.ReadGuides(filepath.Join(t.TempDir(), "missing")); g != nil || err != nil {
		t.Errorf("ReadGuides(missing) = %v, %v; want nil, nil", g, err)
	}
}

func TestReadExamplesParseError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x_test.go"), []byte("package x_test\n\nfunc {"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := gen.ReadExamples(dir, "example.com/x"); err == nil {
		t.Error("ReadExamples() succeeded on a broken file")
	}
}

func TestExampleTitle(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"":                 "Package",
		"_ssh":             "Package (ssh)",
		"New":              "New",
		"Host_Command":     "Host.Command",
		"Host_Command_ssh": "Host.Command (ssh)",
		"Host_ssh":         "Host (ssh)",
	} {
		if got := gen.ExampleTitle(name); got != want {
			t.Errorf("ExampleTitle(%q) = %q, want %q", name, got, want)
		}
	}
	_ = cmp.Diff
}
