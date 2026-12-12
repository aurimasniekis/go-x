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
	m := &repo.Manifest{Modules: []repo.Module{{Name: "ulid"}}}
	tests := []struct {
		opts scaffold.Options
		want string
	}{
		{scaffold.Options{Name: "clock", Tier: repo.Foundation, Description: "Clocks."}, ""},
		{scaffold.Options{Name: "Clock", Tier: repo.Foundation, Description: "x"}, "must match"},
		{scaffold.Options{Name: "utils", Tier: repo.Foundation, Description: "x"}, "forbidden"},
		{scaffold.Options{Name: "ulid", Tier: repo.Foundation, Description: "x"}, "already exists"},
		{scaffold.Options{Name: "clock", Tier: "core", Description: "x"}, "tier"},
		{scaffold.Options{Name: "clock", Tier: repo.Feature, Description: " "}, "description is required"},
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
		"docs/content/modules/_index.md", "docs/content/modules/clock.md",
	} {
		if !slices.Contains(files, want) {
			t.Errorf("Create() did not report %s; got %v", want, files)
		}
	}
	doc, _ := os.ReadFile(filepath.Join(f.Root, "clock", "doc.go"))
	if !strings.HasPrefix(string(doc), "// Package clock provides testable clocks and timers.\n") {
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
