package changed_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/scripts/internal/changed"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

func TestSelect(t *testing.T) {
	t.Parallel()
	m := &repo.Manifest{Modules: []repo.Module{{Name: "auth"}, {Name: "clock"}, {Name: "llm"}, {Name: "ulid"}, {Name: "web"}}}
	// web -> auth -> ulid -> clock; llm is independent.
	deps := map[string][]string{"web": {"auth"}, "auth": {"ulid"}, "ulid": {"clock"}}
	tests := []struct {
		name  string
		files []string
		want  []string
	}{
		{"nothing", nil, []string{}},
		{"unrelated file", []string{"README.md", "docs/content/_index.md"}, []string{}},
		{"leaf module", []string{"web/server.go"}, []string{"web"}},
		{"independent module", []string{"llm/README.md"}, []string{"llm"}},
		{"transitive dependents", []string{"clock/clock.go"}, []string{"auth", "clock", "ulid", "web"}},
		{"middle module", []string{"auth/x.go", "llm/y.go"}, []string{"auth", "llm", "web"}},
		{"shared lint config", []string{"ulid/x.go", ".golangci.yml"}, []string{"auth", "clock", "llm", "ulid", "web"}},
		{"automation", []string{"scripts/internal/gen/gen.go"}, []string{"auth", "clock", "llm", "ulid", "web"}},
		{"manifest", []string{"modules.json"}, []string{"auth", "clock", "llm", "ulid", "web"}},
		{"ci workflow", []string{".github/workflows/ci.yml"}, []string{"auth", "clock", "llm", "ulid", "web"}},
		{"other workflow", []string{".github/workflows/docs.yml"}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := changed.Select(m, deps, tt.files)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Select() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestSelectExamples(t *testing.T) {
	t.Parallel()
	m := &repo.Manifest{
		Modules:  []repo.Module{{Name: "auth"}, {Name: "logger"}, {Name: "ulid"}},
		Examples: []string{"examples/hello", "examples/login"},
	}
	// hello uses ulid and logger; login uses auth, which uses ulid.
	deps := map[string][]string{
		"examples/hello": {"logger", "ulid"},
		"examples/login": {"auth"},
		"auth":           {"ulid"},
	}
	tests := []struct {
		name  string
		files []string
		want  []string
	}{
		{"example only", []string{"examples/hello/main.go"}, []string{"examples/hello"}},
		{"example docs", []string{"examples/login/README.md"}, []string{"examples/login"}},
		{"direct dependency", []string{"logger/logger.go"}, []string{"examples/hello", "logger"}},
		{"transitive dependency", []string{"ulid/ulid.go"}, []string{"auth", "examples/hello", "examples/login", "ulid"}},
		{"unrelated module", []string{"auth/x.go"}, []string{"auth", "examples/login"}},
		{"examples directory itself", []string{"examples/README.md"}, []string{}},
		{"shared config", []string{"Makefile"}, []string{"auth", "logger", "ulid", "examples/hello", "examples/login"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := changed.Select(m, deps, tt.files)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Select() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestModulesExamples(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.AddModule("web", repo.Feature)
	f.AddExample("hello", "ulid")
	base := f.Commit("modules")
	f.Write("ulid/ulid.go", "package ulid\n")
	f.Commit("change ulid")

	got, err := changed.Modules(t.Context(), f.Root, base, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"examples/hello", "ulid"}, got); diff != "" {
		t.Errorf("Modules() mismatch (-want +got):\n%s", diff)
	}
	got, err = changed.Modules(t.Context(), f.Root, "", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"ulid", "web", "examples/hello"}, got); diff != "" {
		t.Errorf("Modules() with no base mismatch (-want +got):\n%s", diff)
	}
}

func TestSelectNested(t *testing.T) {
	t.Parallel()
	m := &repo.Manifest{Modules: []repo.Module{{Name: "claude/headless"}, {Name: "claude/settings"}, {Name: "herdr/core"}}}
	deps := map[string][]string{"herdr/core": {"claude/settings"}}
	tests := []struct {
		name  string
		files []string
		want  []string
	}{
		{"nested leaf", []string{"claude/headless/run.go"}, []string{"claude/headless"}},
		{"nested dependency", []string{"claude/settings/x.go"}, []string{"claude/settings", "herdr/core"}},
		{"parent directory only", []string{"claude/README.md"}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := changed.Select(m, deps, tt.files)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Select() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestModules(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("auth", repo.Feature, "ulid")
	f.AddModule("llm", repo.Feature)
	f.AddModule("ulid", repo.Foundation)
	base := f.Commit("modules")
	f.Write("ulid/ulid.go", "package ulid\n")
	f.Commit("change ulid")

	tests := []struct {
		name string
		base string
		want []string
	}{
		{"diff against base", base, []string{"auth", "ulid"}},
		{"empty base selects all", "", []string{"auth", "llm", "ulid"}},
		{"zero base selects all", "0000000000000000000000000000000000000000", []string{"auth", "llm", "ulid"}},
		{"unknown base selects all", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", []string{"auth", "llm", "ulid"}},
		{"head itself changes nothing", "HEAD", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := changed.Modules(t.Context(), f.Root, tt.base, "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Modules() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
