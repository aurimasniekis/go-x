package repo_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

func TestValidName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		want bool
	}{
		{"ulid", true},
		{"x509", true},
		{"a", true},
		{"", false},
		{"Ulid", false},
		{"1ulid", false},
		{"go-x", false},
		{"my_mod", false},
		{strings.Repeat("a", 65), false},
		{"claude/headless", true},
		{"herdr/core", true},
		{"a/b/c", true},
		{"claude/", false},
		{"/claude", false},
		{"claude//headless", false},
		{"claude/Headless", false},
		{"llm/v2", false},
		{"v2", false},
		{"v", true},
		{"vx", true},
		{"v2x", true},
		{strings.Repeat("ab/", 34) + "ab", false},
	}
	for _, tt := range tests {
		if got := repo.ValidName(tt.name); got != tt.want {
			t.Errorf("ValidName(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestIsForbiddenName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"common", "util", "utils", "helpers", "shared", "misc", "base"} {
		if !repo.IsForbiddenName(name) {
			t.Errorf("IsForbiddenName(%q) = false, want true", name)
		}
	}
	if repo.IsForbiddenName("ulid") {
		t.Error(`IsForbiddenName("ulid") = true, want false`)
	}
	if !repo.IsForbiddenName("claude/utils") {
		t.Error(`IsForbiddenName("claude/utils") = false, want true`)
	}
	if repo.IsForbiddenName("claude/headless") {
		t.Error(`IsForbiddenName("claude/headless") = true, want false`)
	}
}

func TestPackageName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"ulid": "ulid", "claude/headless": "headless", "herdr/core": "core"} {
		if got := repo.PackageName(name); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestModuleOf(t *testing.T) {
	t.Parallel()
	m := &repo.Manifest{Root: "github.com/o/go-x", Modules: []repo.Module{{Name: "claude/headless"}, {Name: "claude/settings"}, {Name: "ulid"}}}
	tests := []struct {
		rel  string
		want string
		ok   bool
	}{
		{"ulid", "ulid", true},
		{"ulid/ulid.go", "ulid", true},
		{"ulidx/a.go", "", false},
		{"claude/headless/run.go", "claude/headless", true},
		{"claude/headless/v2/run.go", "claude/headless", true},
		{"claude/settings", "claude/settings", true},
		{"claude/README.md", "", false},
		{"claude", "", false},
	}
	for _, tt := range tests {
		if got, ok := m.ModuleOf(tt.rel); got != tt.want || ok != tt.ok {
			t.Errorf("ModuleOf(%q) = %q, %v; want %q, %v", tt.rel, got, ok, tt.want, tt.ok)
		}
	}
	for ip, want := range map[string]string{
		"github.com/o/go-x/claude/headless":         "claude/headless",
		"github.com/o/go-x/claude/headless/v2/wire": "claude/headless",
		"github.com/o/go-x/claude/other":            "claude",
		"github.com/o/go-x/scripts/internal/gen":    "scripts",
	} {
		if got, ok := m.SiblingOf(ip); !ok || got != want {
			t.Errorf("SiblingOf(%q) = %q, %v; want %q, true", ip, got, ok, want)
		}
	}
}

func TestManifestValidate(t *testing.T) {
	t.Parallel()
	valid := func() repo.Manifest {
		return repo.Manifest{
			Root:   "example.com/x",
			Go:     "1.27.0",
			Owners: []string{"@o"},
			Modules: []repo.Module{
				{Name: "auth", Tier: repo.Feature, Description: "Auth.", Allow: []string{"web"}},
				{Name: "ulid", Tier: repo.Foundation, Description: "IDs."},
				{Name: "web", Tier: repo.Feature, Description: "Web."},
			},
		}
	}
	tests := []struct {
		name   string
		mutate func(m *repo.Manifest)
		want   []string
	}{
		{"valid", func(*repo.Manifest) {}, nil},
		{"empty root", func(m *repo.Manifest) { m.Root = "" }, []string{"manifest: root is empty"}},
		{"bad go", func(m *repo.Manifest) { m.Go = "1.x" }, []string{`manifest: go "1.x" is not a valid Go version`}},
		{"module inside module", func(m *repo.Manifest) {
			m.Modules = append(m.Modules, repo.Module{Name: "web/api", Tier: repo.Feature, Description: "x"})
		}, []string{`manifest: module "web/api" is inside module "web"; modules must not contain other modules`}},
		{"bad name", func(m *repo.Manifest) { m.Modules[1].Name = "Ulid" }, []string{
			`manifest: module name "Ulid" must be lowercase path segments matching [a-z][a-z0-9]* (e.g. ulid, claude/headless), none of the form vN`,
			`manifest: modules must be sorted by name ("auth" before "Ulid")`,
		}},
		{"forbidden name", func(m *repo.Manifest) { m.Modules[1].Name = "util" }, []string{
			`manifest: module name "util" is forbidden; name it after what it provides`,
		}},
		{"duplicate", func(m *repo.Manifest) { m.Modules[2].Name = "ulid" }, []string{
			`manifest: module "ulid" is listed twice`,
			`manifest: module "auth" allows unknown module "web"`,
		}},
		{"unsorted", func(m *repo.Manifest) { m.Modules[0], m.Modules[1] = m.Modules[1], m.Modules[0] }, []string{
			`manifest: modules must be sorted by name ("ulid" before "auth")`,
		}},
		{"no owners", func(m *repo.Manifest) { m.Owners = nil }, []string{"manifest: owners is empty"}},
		{"bad owners", func(m *repo.Manifest) { m.Owners = []string{"o"}; m.Modules[1].Owners = []string{"team"} }, []string{
			`manifest: owner "o" must start with @`,
			`manifest: module "ulid" owner "team" must start with @`,
		}},
		{"bad tier", func(m *repo.Manifest) { m.Modules[1].Tier = "core" }, []string{`manifest: module "ulid" has unknown tier "core"`}},
		{"no description", func(m *repo.Manifest) { m.Modules[1].Description = " " }, []string{`manifest: module "ulid" has no description`}},
		{"foundation allow", func(m *repo.Manifest) { m.Modules[1].Allow = []string{"web"} }, []string{
			`manifest: foundation module "ulid" cannot allow feature imports`,
		}},
		{"allow unknown", func(m *repo.Manifest) { m.Modules[0].Allow = []string{"nope"} }, []string{`manifest: module "auth" allows unknown module "nope"`}},
		{"allow foundation", func(m *repo.Manifest) { m.Modules[0].Allow = []string{"ulid"} }, []string{
			`manifest: module "auth" allows "ulid", which is not a feature module (no allowance needed)`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := valid()
			tt.mutate(&m)
			if diff := cmp.Diff(tt.want, m.Validate()); diff != "" {
				t.Errorf("Validate() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestManifestHelpers(t *testing.T) {
	t.Parallel()
	m := &repo.Manifest{Root: "github.com/o/go-x", Tooling: []string{"scripts", "scripts/tools/*"}}
	if got, ok := m.SiblingOf("github.com/o/go-x/llm/v2/client"); !ok || got != "llm" {
		t.Errorf("SiblingOf = %q, %v; want llm, true", got, ok)
	}
	if _, ok := m.SiblingOf("github.com/o/go-xx/llm"); ok {
		t.Error("SiblingOf matched a different repository")
	}
	for dir, want := range map[string]bool{"scripts": true, "scripts/tools/hugo": true, "scripts/tools": false, "ulid": false} {
		if got := m.IsTooling(dir); got != want {
			t.Errorf("IsTooling(%q) = %v, want %v", dir, got, want)
		}
	}
	if got := m.GitHubURL(); got != "https://github.com/o/go-x" {
		t.Errorf("GitHubURL() = %q", got)
	}
	if got := m.GitHubRepo(); got != "o/go-x" {
		t.Errorf("GitHubRepo() = %q", got)
	}
}

func TestLoadSaveRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := &repo.Manifest{Root: "example.com/x", Go: "1.27.0", Modules: []repo.Module{
		{Name: "web", Tier: repo.Feature, Description: "Web."},
		{Name: "ulid", Tier: repo.Foundation, Description: "IDs."},
	}}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"ulid", "web"}, got.Names()); diff != "" {
		t.Errorf("Save did not sort modules (-want +got):\n%s", diff)
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, repo.ManifestFile), []byte(`{"root":"x","modulez":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Load(dir); err == nil || !strings.Contains(err.Error(), "modulez") {
		t.Errorf("Load() error = %v, want unknown field error", err)
	}
}

func TestFindRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, repo.ManifestFile), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(dir, "a", "b")
	if err := os.MkdirAll(nested, 0o750); err != nil {
		t.Fatal(err)
	}
	got, err := repo.FindRoot(nested)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(dir)
	if gotEval, _ := filepath.EvalSymlinks(got); gotEval != want {
		t.Errorf("FindRoot() = %q, want %q", got, dir)
	}
	if _, err := repo.FindRoot(t.TempDir()); !errors.Is(err, repo.ErrNoManifest) {
		t.Errorf("FindRoot(empty) error = %v, want ErrNoManifest", err)
	}
}

func TestModulePaths(t *testing.T) {
	t.Parallel()
	m := &repo.Manifest{Root: "example.com/x", Modules: []repo.Module{{Name: "llm"}}}
	for p, want := range map[string]bool{
		"example.com/x/llm": true, "example.com/x/llm/v2": true, "example.com/x/llm/v12": true,
		"example.com/x/llm/v1": false, "example.com/x/llm/v02": false, "example.com/x/llm/x": false,
		"example.com/x/llmx": false, "example.com/x/web": false,
	} {
		if got := m.IsModulePath("llm", p); got != want {
			t.Errorf("IsModulePath(llm, %q) = %v, want %v", p, got, want)
		}
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "llm"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "llm", "go.mod"), []byte("module example.com/x/llm/v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.ImportPath("llm"); got != "example.com/x/llm" {
		t.Errorf("ImportPath before ResolvePaths = %q", got)
	}
	m.ResolvePaths(dir)
	if got := m.ImportPath("llm"); got != "example.com/x/llm/v2" {
		t.Errorf("ImportPath after ResolvePaths = %q", got)
	}
}

func TestExamples(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(rel string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("modules.json")
	if err := os.WriteFile(filepath.Join(root, "modules.json"), []byte(`{"root": "example.com/x", "go": "1.27.0", "owners": ["@o"], "modules": [], "tooling": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	write("examples/zeta/go.mod")
	write("examples/hello/go.mod")
	write("examples/hello/sub/go.mod")
	write("examples/nogomod/main.go")
	write("examples/_hidden/go.mod")
	write("examples/README.md")

	m, err := repo.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"examples/hello", "examples/zeta"}
	if diff := cmp.Diff(want, m.Examples); diff != "" {
		t.Errorf("Load().Examples mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(want, m.AllNames()); diff != "" {
		t.Errorf("AllNames() mismatch (-want +got):\n%s", diff)
	}
	for rel, want := range map[string]string{"examples/hello": "examples/hello", "examples/hello/main.go": "examples/hello", "examples/hellox": "", "examples": ""} {
		if got, _ := m.ExampleOf(rel); got != want {
			t.Errorf("ExampleOf(%q) = %q, want %q", rel, got, want)
		}
	}
	for dir, want := range map[string]bool{"examples/hello": true, "examples/hello/sub": false, "examples": false, "examples/": false, "ulid": false} {
		if got := repo.IsExample(dir); got != want {
			t.Errorf("IsExample(%q) = %v, want %v", dir, got, want)
		}
	}
}

func TestValidateReservesExamples(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"examples", "examples/auth"} {
		m := &repo.Manifest{Root: "example.com/x", Go: "1.27.0", Owners: []string{"@o"}, Modules: []repo.Module{{Name: name, Tier: repo.Foundation, Description: "d"}}}
		var found bool
		for _, p := range m.Validate() {
			found = found || strings.Contains(p, "is reserved")
		}
		if !found {
			t.Errorf("Validate() accepted module name %q", name)
		}
	}
}
