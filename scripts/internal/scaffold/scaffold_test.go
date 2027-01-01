package scaffold_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/scripts/internal/gen"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
	"github.com/aurimasniekis/go-x/scripts/internal/scaffold"
	"github.com/aurimasniekis/go-x/scripts/internal/structure"
)

func TestValidate(t *testing.T) {
	t.Parallel()
	m := &repo.Manifest{Modules: []repo.Module{{Name: "ulid"}, {Name: "web/api"}}}
	tests := []struct {
		opts scaffold.Options
		want string
	}{
		{scaffold.Options{Name: "clock", Tier: repo.Foundation, Description: "Clocks."}, ""},
		{scaffold.Options{Name: "Clock", Tier: repo.Foundation, Description: "x"}, "must be lowercase path segments"},
		{scaffold.Options{Name: "utils", Tier: repo.Foundation, Description: "x"}, "forbidden"},
		{scaffold.Options{Name: "claude/headless", Tier: repo.Feature, Description: "Headless Claude."}, ""},
		{scaffold.Options{Name: "claude/utils", Tier: repo.Foundation, Description: "x"}, "forbidden"},
		{scaffold.Options{Name: "ulid/typed", Tier: repo.Foundation, Description: "x"}, `would be inside module "ulid"`},
		{scaffold.Options{Name: "llm/v2", Tier: repo.Foundation, Description: "x"}, "must be lowercase path segments"},
		{scaffold.Options{Name: "ulid", Tier: repo.Foundation, Description: "x"}, "already exists"},
		{scaffold.Options{Name: "clock", Tier: "core", Description: "x"}, "tier"},
		{scaffold.Options{Name: "clock", Tier: repo.Feature, Description: " "}, "description is required"},
		{scaffold.Options{Name: "web", Tier: repo.Feature, Description: "x"}, `would contain module "web/api"`},
	}
	for _, tt := range tests {
		err := tt.opts.Validate(m)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("Validate(%+v) = %v, want %q", tt.opts, err, tt.want)
		}
	}
}

func TestCreate(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.SaveManifest()
	if _, err := gen.Write(f.Root, f.Manifest); err != nil {
		t.Fatal(err)
	}
	f.Commit("ulid")

	m, err := repo.Load(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	files, err := scaffold.Create(f.Root, m, scaffold.Options{Name: "clock", Tier: repo.Foundation, Description: "Testable clocks and timers"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"clock/go.mod", "clock/doc.go", "clock/README.md", "clock/CHANGELOG.md", "clock/example_test.go",
		"modules.json", "README.md", ".github/CODEOWNERS", "release-please-config.json",
		"docs/content/modules/_index.md", "docs/content/modules/clock/_index.md", "docs/content/modules/clock/examples.md",
	} {
		if !slices.Contains(files, want) {
			t.Errorf("Create() did not report %s; got %v", want, files)
		}
	}
	doc, _ := os.ReadFile(filepath.Join(f.Root, "clock", "doc.go"))
	if !strings.HasPrefix(string(doc), "// Package clock is the clock module. Testable clocks and timers.\n") {
		t.Errorf("doc.go:\n%s", doc)
	}

	// The scaffold passes the structure check and the generated files are
	// current.
	problems, err := structure.Check(t.Context(), f.Root)
	if err != nil || len(problems) > 0 {
		t.Errorf("structure.Check after Create = %v, %v", problems, err)
	}
	reloaded, _ := repo.Load(f.Root)
	if stale, err := gen.Check(f.Root, reloaded); err != nil || len(stale) > 0 {
		t.Errorf("gen.Check after Create = %v, %v", stale, err)
	}

	// The new module builds and its example passes.
	cmd := exec.CommandContext(t.Context(), "go", "test", "./...")
	cmd.Dir = filepath.Join(f.Root, "clock")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("go test in scaffold: %v\n%s", err, out)
	}

	if _, err := scaffold.Create(f.Root, reloaded, scaffold.Options{Name: "clock", Tier: repo.Foundation, Description: "x"}); err == nil {
		t.Error("Create() of an existing module succeeded")
	}
	if err := os.Mkdir(filepath.Join(f.Root, "stray"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := scaffold.Create(f.Root, reloaded, scaffold.Options{Name: "stray", Tier: repo.Foundation, Description: "x"}); err == nil {
		t.Error("Create() over an existing directory succeeded")
	}
}

func TestCreateNested(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.SaveManifest()
	if _, err := gen.Write(f.Root, f.Manifest); err != nil {
		t.Fatal(err)
	}
	f.Commit("ulid")

	m, err := repo.Load(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude/headless", "claude/settings", "policy/core"} {
		if _, err := scaffold.Create(f.Root, m, scaffold.Options{Name: name, Tier: repo.Feature, Description: "Nested " + name}); err != nil {
			t.Fatalf("Create(%s): %v", name, err)
		}
	}
	doc, _ := os.ReadFile(filepath.Join(f.Root, "claude", "headless", "doc.go"))
	if !strings.Contains(string(doc), "\npackage headless\n") || !strings.HasPrefix(string(doc), "// Package headless is the claude/headless module. ") {
		t.Errorf("claude/headless/doc.go:\n%s", doc)
	}
	// A core module takes its parent's package name; its module path keeps
	// the core segment (ADR 0009).
	core, _ := os.ReadFile(filepath.Join(f.Root, "policy", "core", "doc.go"))
	if !strings.HasPrefix(string(core), "// Package policy is the policy/core module. ") || !strings.Contains(string(core), "\npackage policy\n") {
		t.Errorf("policy/core/doc.go:\n%s", core)
	}
	example, _ := os.ReadFile(filepath.Join(f.Root, "policy", "core", "example_test.go"))
	if !strings.HasPrefix(string(example), "package policy_test\n") {
		t.Errorf("policy/core/example_test.go:\n%s", example)
	}
	if problems, err := structure.Check(t.Context(), f.Root); err != nil || len(problems) > 0 {
		t.Errorf("structure.Check after nested Create = %v, %v", problems, err)
	}
	gomod, _ := os.ReadFile(filepath.Join(f.Root, "claude", "settings", "go.mod"))
	if !strings.HasPrefix(string(gomod), "module example.com/x/claude/settings\n") {
		t.Errorf("claude/settings/go.mod:\n%s", gomod)
	}
	for _, p := range []string{"docs/content/modules/claude/headless/_index.md", "docs/content/modules/claude/settings/_index.md"} {
		if _, err := os.Stat(filepath.Join(f.Root, filepath.FromSlash(p))); err != nil {
			t.Errorf("docs page %s: %v", p, err)
		}
	}
	for file, want := range map[string]string{
		".github/CODEOWNERS":             "/claude/headless/ ",
		"release-please-config.json":     `"claude/headless": {`,
		"README.md":                      "filter=claude%2Fheadless%2Fv*",
		"docs/content/modules/_index.md": "[claude/settings](claude/settings/_index.md)",
	} {
		data, _ := os.ReadFile(filepath.Join(f.Root, filepath.FromSlash(file)))
		if !strings.Contains(string(data), want) {
			t.Errorf("%s does not contain %q:\n%s", file, want, data)
		}
	}

	problems, err := structure.Check(t.Context(), f.Root)
	if err != nil || len(problems) > 0 {
		t.Errorf("structure.Check after nested Create = %v, %v", problems, err)
	}
	reloaded, _ := repo.Load(f.Root)
	if stale, err := gen.Check(f.Root, reloaded); err != nil || len(stale) > 0 {
		t.Errorf("gen.Check after nested Create = %v, %v", stale, err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "test", "./...")
	cmd.Dir = filepath.Join(f.Root, "claude", "headless")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("go test in nested scaffold: %v\n%s", err, out)
	}

	// Removing a nested module from the manifest makes its page stale.
	reloaded.Modules = slices.DeleteFunc(reloaded.Modules, func(mod repo.Module) bool { return mod.Name == "claude/settings" })
	stale, err := gen.Check(f.Root, reloaded)
	if err != nil || !slices.Contains(stale, "docs/content/modules/claude/settings/_index.md") {
		t.Errorf("gen.Check after removing claude/settings = %v, %v; want its docs page stale", stale, err)
	}
}
