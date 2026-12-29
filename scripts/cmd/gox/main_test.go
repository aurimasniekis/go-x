package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

// gox runs the CLI against the fixture and returns exit code and output.
func gox(t *testing.T, f *repotest.Fixture, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	t.Setenv("GOX_ROOT", f.Root)
	var out, errOut bytes.Buffer
	code = run(t.Context(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// The tests below set GOX_ROOT with t.Setenv, so they cannot run in parallel.

func TestUsage(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	if code, out, _ := gox(t, f, "help"); code != 0 || !strings.Contains(out, "check-structure") {
		t.Errorf("help: code %d, output %q", code, out)
	}
	if code, _, _ := gox(t, f); code != 2 {
		t.Errorf("no args: code %d, want 2", code)
	}
	if code, _, errOut := gox(t, f, "nope"); code != 2 || !strings.Contains(errOut, `unknown command "nope"`) {
		t.Errorf("unknown command: code %d, stderr %q", code, errOut)
	}
	if code, _, errOut := gox(t, f, "modules", "--bogus"); code != 2 || !strings.Contains(errOut, "bogus") {
		t.Errorf("bad flag: code %d, stderr %q", code, errOut)
	}
	if code, _, errOut := gox(t, f, "modules", "extra"); code != 2 || !strings.Contains(errOut, "unexpected arguments") {
		t.Errorf("extra args: code %d, stderr %q", code, errOut)
	}
}

func TestModulesCommand(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.AddModule("web", repo.Feature)
	f.AddExample("hello", "ulid")
	tests := []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"modules"}, 0, "ulid\nweb\n"},
		{[]string{"modules", "--json"}, 0, "[\"ulid\",\"web\"]\n"},
		{[]string{"modules", "--only", "web"}, 0, "web\n"},
		{[]string{"modules", "--tier", "foundation"}, 0, "ulid\n"},
		{[]string{"modules", "--tier", "feature", "--json", "--only", "ulid"}, 0, "[]\n"},
		{[]string{"modules", "--only", "ghost"}, 2, ""},
		{[]string{"modules", "--examples"}, 0, "ulid\nweb\nexamples/hello\n"},
		{[]string{"modules", "--examples", "--only", "examples/hello,ulid"}, 0, "examples/hello\nulid\n"},
		{[]string{"modules", "--only", "examples/hello"}, 2, ""},
	}
	for _, tt := range tests {
		code, out, _ := gox(t, f, tt.args...)
		if code != tt.code || out != tt.out {
			t.Errorf("gox %v = %d, %q; want %d, %q", tt.args, code, out, tt.code, tt.out)
		}
	}
}

func TestChangedCommand(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.AddModule("web", repo.Feature)
	base := f.Commit("modules")
	f.Write("web/x.go", "package web\n")
	f.Commit("web")
	if code, out, errOut := gox(t, f, "changed", "--base", base, "--json"); code != 0 || out != "[\"web\"]\n" {
		t.Errorf("changed: %d, %q, %q", code, out, errOut)
	}
}

func TestChangedCommandExamples(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.AddExample("hello", "ulid")
	base := f.Commit("modules")
	f.Write("ulid/x.go", "package ulid\n")
	f.Commit("ulid")
	if code, out, errOut := gox(t, f, "changed", "--base", base, "--json"); code != 0 || out != "[\"examples/hello\",\"ulid\"]\n" {
		t.Errorf("changed: %d, %q, %q", code, out, errOut)
	}
	if code, out, errOut := gox(t, f, "changed", "--base", base, "--json", "--libraries"); code != 0 || out != "[\"ulid\"]\n" {
		t.Errorf("changed --libraries: %d, %q, %q", code, out, errOut)
	}
}

func TestWorkCommand(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	if code, _, errOut := gox(t, f, "work"); code != 0 {
		t.Fatalf("work: %d, %q", code, errOut)
	}
	data, err := os.ReadFile(filepath.Join(f.Root, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\t./ulid\n") || strings.Contains(string(data), "examples") {
		t.Errorf("go.work does not use ./ulid:\n%s", data)
	}
}

func TestCheckStructureAndGenCommands(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.Commit("ulid")

	if code, out, _ := gox(t, f, "gen", "--check"); code != 1 || !strings.Contains(out, "README.md is out of date") {
		t.Errorf("gen --check before gen: %d, %q", code, out)
	}
	if code, out, errOut := gox(t, f, "gen"); code != 0 || !strings.Contains(out, "updated docs/content/modules/ulid/_index.md") {
		t.Errorf("gen: %d, %q, %q", code, out, errOut)
	}
	if code, out, _ := gox(t, f, "gen", "--check"); code != 0 {
		t.Errorf("gen --check after gen: %d, %q", code, out)
	}

	f.Write("ulid/README.md", "# ulid\n\n[gone](gone.go)\n")
	gox(t, f, "gen")
	if code, out, _ := gox(t, f, "gen", "--check"); code != 1 || !strings.Contains(out, "ulid/README.md:3: link \"gone.go\"") {
		t.Errorf("gen --check with a broken link: %d, %q", code, out)
	}

	if code, out, errOut := gox(t, f, "check-structure"); code != 0 || out != "structure: ok\n" {
		t.Errorf("check-structure: %d, %q, %q", code, out, errOut)
	}
	f.Write("ulid/go.mod", "module example.com/x/ulid\n\ngo 1.27.0\n\nreplace a => ../a\n")
	if code, out, _ := gox(t, f, "check-structure"); code != 1 || !strings.Contains(out, "replace directives") {
		t.Errorf("check-structure with replace: %d, %q", code, out)
	}
}

func TestNewModuleCommand(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	code, out, errOut := gox(t, f, "new-module", "--name", "clock", "--tier", "foundation", "--desc", "Testable clocks")
	if code != 0 || !strings.Contains(out, "wrote clock/doc.go") || !strings.Contains(out, "make check MODULE=clock") {
		t.Fatalf("new-module: %d, %q, %q", code, out, errOut)
	}
	if code, _, errOut := gox(t, f, "new-module", "--name", "clock", "--tier", "foundation", "--desc", "x"); code != 1 || !strings.Contains(errOut, "already exists") {
		t.Errorf("duplicate new-module: %d, %q", code, errOut)
	}
}

func TestReleaseCommandsUsage(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	tests := []struct {
		args []string
		code int
		want string
	}{
		{[]string{"patchcov"}, 2, "usage: gox patchcov"},
		{[]string{"patchcov", "--bogus"}, 2, "bogus"},
		{[]string{"patchcov", "--base", "HEAD", "/nonexistent.out"}, 1, "read profile"},
		{[]string{"release-check"}, 2, "--module is required"},
		{[]string{"release-check", "--module", "ulid"}, 1, `no entry for "ulid"`},
		{[]string{"release-verify"}, 2, "--tag is required"},
		{[]string{"release-verify", "--tag", "ulid-v1"}, 2, "tag must be"},
		{[]string{"release-verify", "--tag", "ghost/v1.0.0"}, 2, `unknown module "ghost"`},
		{[]string{"bump-sibling"}, 2, "--dep is required"},
		{[]string{"bump-sibling", "--dep", "ulid", "--only", "ghost"}, 2, "unknown module"},
		{[]string{"bump-sibling", "--dep", "ulid"}, 1, "no release yet"},
		{[]string{"apidiff", "--only", "ghost"}, 2, "unknown module"},
	}
	for _, tt := range tests {
		code, _, errOut := gox(t, f, tt.args...)
		if code != tt.code || !strings.Contains(errOut, tt.want) {
			t.Errorf("gox %v = %d, %q; want %d containing %q", tt.args, code, errOut, tt.code, tt.want)
		}
	}
}

func TestAPIDiffCommandUnreleased(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	report := filepath.Join(t.TempDir(), "api.md")
	code, out, errOut := gox(t, f, "apidiff", "--markdown", report)
	if code != 0 || !strings.Contains(out, "ulid: ok: not released yet") {
		t.Errorf("apidiff: %d, %q, %q", code, out, errOut)
	}
	if data, err := os.ReadFile(report); err != nil || !strings.Contains(string(data), "| `ulid` | — | ✅") {
		t.Errorf("report: %q, %v", data, err)
	}
}

func TestPatchcovCommand(t *testing.T) { //nolint:paralleltest // uses t.Setenv.
	f := repotest.New(t)
	base := f.Commit("base")
	f.Write("ulid/x.go", "package ulid\n\nfunc A() int {\n\treturn 1\n}\n")
	f.Commit("x")
	prof := filepath.Join(t.TempDir(), "c.out")
	if err := os.WriteFile(prof, []byte("mode: set\nexample.com/x/ulid/x.go:3.14,5.2 1 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := gox(t, f, "patchcov", "--base", base, prof)
	if code != 1 || !strings.Contains(out, "❌ **0.0%**") {
		t.Errorf("patchcov uncovered: %d, %q", code, out)
	}
	code, _, _ = gox(t, f, "patchcov", "--base", base, "--threshold", "0", prof)
	if code != 0 {
		t.Errorf("patchcov with threshold 0: %d", code)
	}
}
