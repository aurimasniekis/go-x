package gen_test

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/scripts/internal/gen"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

var update = flag.Bool("update", false, "rewrite golden files")

// golden compares got with testdata/<name>, rewriting it with -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(string(want), string(got)); diff != "" {
		t.Errorf("%s mismatch (-want +got):\n%s", name, diff)
	}
}

func manifest() *repo.Manifest {
	return &repo.Manifest{
		Root:   "github.com/o/go-x",
		Go:     "1.27.0",
		Owners: []string{"@o"},
		Modules: []repo.Module{
			{Name: "llm", Tier: repo.Feature, Description: "Clients for LLM APIs | streaming.", Owners: []string{"@o/ai"}},
			{Name: "ulid", Tier: repo.Foundation, Description: "Sortable unique identifiers."},
		},
	}
}

func TestGolden(t *testing.T) {
	t.Parallel()
	m := manifest()
	guide := "---\ntitle: Over SSH\nweight: 10\n---\n\nSee [the overview](_index.md), [the code](../ulid.go) and [another guide](other.md).\n"
	readme := []byte("# ulid\n\n[![Go Reference](x)](y)\n\nSortable IDs. See [the changelog](CHANGELOG.md) and [spec](https://github.com/ulid/spec).\n\n## Install\n\n```sh\ngo get x\n```\n\n## Usage\n\nCall [New](#new).\n")
	tests := []struct {
		name string
		got  []byte
	}{
		{"readme_table.md", gen.ReadmeTable(m)},
		{"readme_table_empty.md", gen.ReadmeTable(&repo.Manifest{Root: m.Root})},
		{"docs_index.md", gen.DocsIndex(m)},
		{"docs_page.md", gen.DocsPage(m, m.Modules[1], readme, []gen.Guide{{File: "ssh.md", Title: "Over SSH"}}, true)},
		{"guide_page.md", gen.GuidePage(m, m.Modules[1], gen.Guide{File: "ssh.md", Title: "Over SSH", Body: []byte(guide)})},
		{"work.golden", gen.WorkFile(m)},
		{"codeowners.golden", gen.CodeownersBlock(m)},
		{"release-please-config.golden.json", releaseConfig(t, m)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			golden(t, tt.name, tt.got)
		})
	}
}

func TestWriteAndCheck(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.AddModule("web", repo.Feature)
	f.Write("docs/content/modules/handwritten.md", "# kept\n")

	stale, err := gen.Check(f.Root, f.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		".github/CODEOWNERS", "README.md", "docs/content/modules/_index.md",
		"docs/content/modules/ulid/_index.md", "docs/content/modules/web/_index.md", "release-please-config.json",
	}
	if diff := cmp.Diff(want, stale); diff != "" {
		t.Errorf("Check() before Write mismatch (-want +got):\n%s", diff)
	}

	written, err := gen.Write(f.Root, f.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, written); diff != "" {
		t.Errorf("Write() mismatch (-want +got):\n%s", diff)
	}
	if stale, err := gen.Check(f.Root, f.Manifest); err != nil || len(stale) != 0 {
		t.Errorf("Check() after Write = %v, %v; want nothing stale", stale, err)
	}

	// Removing a module deletes its generated page but keeps hand-written ones.
	f.Manifest.Modules = f.Manifest.Modules[:1]
	written, err = gen.Write(f.Root, f.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	wantRemoved := []string{".github/CODEOWNERS", "README.md", "docs/content/modules/_index.md", "docs/content/modules/web/_index.md", "release-please-config.json"}
	if diff := cmp.Diff(wantRemoved, written); diff != "" {
		t.Errorf("Write() after removal mismatch (-want +got):\n%s", diff)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "docs", "content", "modules", "web", "_index.md")); !os.IsNotExist(err) {
		t.Errorf("stale page web/_index.md still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "docs", "content", "modules", "handwritten.md")); err != nil {
		t.Errorf("hand-written page was removed: %v", err)
	}
}

func TestRenderNeedsMarkers(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.Write("README.md", "# no markers\n")
	if _, err := gen.Render(f.Root, f.Manifest); err == nil {
		t.Error("Render() succeeded without README markers")
	}
}

func releaseConfig(t *testing.T, m *repo.Manifest) []byte {
	t.Helper()
	in := `{"$schema": "x", "tag-separator": "/", "packages": {"gone": {"component": "gone"}}}`
	out, err := gen.ReleaseConfig([]byte(in), m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReleaseConfigInvalidJSON(t *testing.T) {
	t.Parallel()
	if _, err := gen.ReleaseConfig([]byte("{"), manifest()); err == nil {
		t.Error("ReleaseConfig accepted invalid JSON")
	}
}
