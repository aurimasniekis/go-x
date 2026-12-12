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
	if !strings.Contains(string(data), "\t./ulid\n") {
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
	if code, out, errOut := gox(t, f, "gen"); code != 0 || !strings.Contains(out, "updated docs/content/modules/ulid.md") {
		t.Errorf("gen: %d, %q, %q", code, out, errOut)
	}
	if code, out, _ := gox(t, f, "gen", "--check"); code != 0 {
		t.Errorf("gen --check after gen: %d, %q", code, out)
	}

	if code, out, errOut := gox(t, f, "check-structure"); code != 0 || out != "structure: ok\n" {
		t.Errorf("check-structure: %d, %q, %q", code, out, errOut)
	}
	f.Write("ulid/go.mod", "module example.com/x/ulid\n\ngo 1.27.0\n\nreplace a => ../a\n")
	if code, out, _ := gox(t, f, "check-structure"); code != 1 || !strings.Contains(out, "replace directives") {
		t.Errorf("check-structure with replace: %d, %q", code, out)
	}
}
