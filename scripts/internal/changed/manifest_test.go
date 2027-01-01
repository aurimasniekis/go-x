package changed_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/scripts/internal/changed"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

// manifestFixture commits auth (which requires ulid), llm, ulid and the
// example hello (which requires llm).
func manifestFixture(t *testing.T) (f *repotest.Fixture, base string) {
	t.Helper()
	f = repotest.New(t)
	f.AddModule("auth", repo.Feature, "ulid")
	f.AddModule("llm", repo.Feature)
	f.AddModule("ulid", repo.Foundation)
	f.AddExample("hello", "llm")
	base = f.Commit("modules")
	return f, base
}

func rewriteManifest(t *testing.T, f *repotest.Fixture, old, repl string) {
	t.Helper()
	data := f.Git("show", "HEAD:"+repo.ManifestFile)
	if !strings.Contains(data, old) {
		t.Fatalf("manifest lacks %q:\n%s", old, data)
	}
	f.Write(repo.ManifestFile, strings.Replace(data, old, repl, 1)+"\n")
}

func TestModulesManifest(t *testing.T) {
	t.Parallel()
	all := []string{"auth", "llm", "ulid", "examples/hello"}
	// add writes a new module the way `make new-module` registers it.
	add := func(_ *testing.T, f *repotest.Fixture) { f.AddModule("web", repo.Feature) }
	allWeb := []string{"auth", "llm", "ulid", "web", "examples/hello"}
	rewrite := func(old, repl string) func(*testing.T, *repotest.Fixture) {
		return func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			rewriteManifest(t, f, old, repl)
		}
	}
	tests := []struct {
		name   string
		change func(*testing.T, *repotest.Fixture)
		want   []string
	}{
		{"added module", add, []string{"web"}},
		{"added module and another change", func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			add(t, f)
			f.Write("llm/llm.go", "package llm\n")
		}, []string{"examples/hello", "llm", "web"}},
		{"added nested module", func(_ *testing.T, f *repotest.Fixture) {
			f.AddModule("claude/headless", repo.Feature)
		}, []string{"claude/headless"}},
		{"changed entry selects dependents", rewrite("The ulid module.", "IDs."), []string{"auth", "ulid"}},
		{"changed entry selects examples", rewrite("The llm module.", "Models."), []string{"examples/hello", "llm"}},
		{"changed tier", rewrite(`"tier": "foundation"`, `"tier": "feature"`), []string{"auth", "ulid"}},
		{"only formatting", rewrite(`"go": `, `"go":   `), []string{}},

		{"removed module", func(_ *testing.T, f *repotest.Fixture) {
			f.Manifest.Modules = f.Manifest.Modules[:2]
			f.SaveManifest()
			f.Git("rm", "-rq", "ulid")
			f.Write("auth/doc.go", "package auth\n")
			f.Write("auth/go.mod", "module "+repotest.Root+"/auth\n\ngo 1.27.0\n")
		}, []string{"auth", "llm", "examples/hello"}},
		{"renamed module", func(_ *testing.T, f *repotest.Fixture) {
			f.Git("mv", "llm", "model")
			f.Manifest.Modules[1].Name = "model"
			f.SaveManifest()
		}, []string{"auth", "model", "ulid", "examples/hello"}},
		{"reordered modules", func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			rewriteManifest(t, f, `"name": "auth"`, `"name": "tmp"`)
			data := strings.NewReplacer(`"name": "llm"`, `"name": "auth"`, `"name": "tmp"`, `"name": "llm"`)
			f.Write(repo.ManifestFile, data.Replace(readManifest(t, f)))
		}, []string{"llm", "auth", "ulid", "examples/hello"}},
		{"duplicate entry", func(_ *testing.T, f *repotest.Fixture) {
			f.Manifest.Modules = append(f.Manifest.Modules, f.Manifest.Modules[2])
			f.SaveManifest()
		}, []string{"auth", "llm", "ulid", "ulid", "examples/hello"}},
		{"changed root", rewrite(`"root": "example.com/x"`, `"root": "example.com/y"`), all},
		{"changed go", rewrite(`"go": "1.27.0"`, `"go": "1.27.1"`), all},
		{"changed owners", rewrite(`"@owner"`, `"@other"`), all},
		{"changed tooling", rewrite(`"scripts/tools/*"`, `"tools/*"`), all},
		{"added module and changed go", func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			add(t, f)
			f.Manifest.Go = "1.27.1"
			f.SaveManifest()
		}, allWeb},
		{"added module and Makefile", func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			add(t, f)
			f.Write("Makefile", "all:\n")
		}, allWeb},
		{"added module and golangci", func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			add(t, f)
			f.Write(".golangci.yml", "version: \"2\"\n")
		}, allWeb},
		{"added module and scripts", func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			add(t, f)
			f.Write("scripts/x.go", "package x\n")
		}, allWeb},
		{"added module and workflow", func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			add(t, f)
			f.Write(".github/workflows/ci.yml", "name: ci\n")
		}, allWeb},
		{"added module and action", func(t *testing.T, f *repotest.Fixture) {
			t.Helper()
			add(t, f)
			f.Write(".github/actions/setup/action.yml", "name: setup\n")
		}, allWeb},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, base := manifestFixture(t)
			tt.change(t, f)
			f.Commit(tt.name)
			got, err := changed.Modules(t.Context(), f.Root, base, "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Modules() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestModulesManifestBase covers a manifest at the base that cannot be
// trusted, followed by a good one that only differs by an added module.
func TestModulesManifestBase(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		base func(good string) string // the base manifest; "" removes the file
	}{
		{"missing", func(string) string { return "" }},
		{"not JSON", func(string) string { return "{" }},
		{"null", func(string) string { return "null" }},
		{"trailing data", func(good string) string { return good + "{}" }},
		{"unknown field", func(good string) string { return strings.Replace(good, "{", `{"new": 1,`, 1) }},
		{"unknown module field", func(good string) string { return strings.Replace(good, `"name"`, `"new": 1, "name"`, 1) }},
		{"wrong type", func(string) string { return `{"modules": {}}` }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, _ := manifestFixture(t)
			good := readManifest(t, f)
			if content := tt.base(good); content == "" {
				f.Git("rm", "-q", repo.ManifestFile)
			} else {
				f.Write(repo.ManifestFile, content)
			}
			base := f.Commit("bad base")
			f.Write(repo.ManifestFile, good)
			f.AddModule("web", repo.Feature)
			f.Commit("add web")

			got, err := changed.Modules(t.Context(), f.Root, base, "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff([]string{"auth", "llm", "ulid", "web", "examples/hello"}, got); diff != "" {
				t.Errorf("Modules() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestModulesManifestCommits covers what depends on the commits compared.
func TestModulesManifestCommits(t *testing.T) {
	t.Parallel()
	f, base := manifestFixture(t)

	// main moves on after the branch point: its manifest change is not part
	// of the branch, which is compared with the merge base.
	f.Git("switch", "-q", "-c", "feature")
	f.AddModule("web", repo.Feature)
	head := f.Commit("add web")
	f.Git("switch", "-q", "main")
	rewriteManifest(t, f, "The llm module.", "Models.")
	main := f.Commit("edit llm on main")
	f.Git("switch", "-q", "feature")

	check := func(name, from, to string, want []string, opts ...changed.Option) {
		t.Helper()
		got, err := changed.Modules(t.Context(), f.Root, from, to, opts...)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("%s: Modules() mismatch (-want +got):\n%s", name, diff)
		}
	}
	all := []string{"auth", "llm", "ulid", "web", "examples/hello"}
	check("merge base", main, head, []string{"web"})
	check("shared manifest", base, head, all, changed.WithSharedManifest())

	// The checked-out manifest does not list what head added.
	f.Git("switch", "-q", "--detach", base)
	check("other checkout", base, head, []string{"auth", "llm", "ulid", "examples/hello"})
}

func readManifest(t *testing.T, f *repotest.Fixture) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.Root, repo.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
