package repo_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

func TestModuleDirs(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.Write("scripts/go.mod", "module x\n")
	f.Write("ulid/testdata/mod/go.mod", "module ignored\n")
	f.Write(".hidden/go.mod", "module ignored\n")
	f.Write("_skip/go.mod", "module ignored\n")
	f.Write("docs/public/go.mod", "module ignored\n")
	got, err := repo.ModuleDirs(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"scripts", "ulid"}, got); diff != "" {
		t.Errorf("ModuleDirs mismatch (-want +got):\n%s", diff)
	}
}

func TestGoFilesSkipsNestedModules(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.Write("ulid/internal/enc/enc.go", "package enc\n")
	f.Write("ulid/v2/go.mod", "module example.com/x/ulid/v2\n")
	f.Write("ulid/v2/doc.go", "package ulid\n")
	f.Write("ulid/testdata/x.go", "package broken\n")
	files, err := repo.GoFiles(f.Root + "/ulid")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, sf := range files {
		got = append(got, sf.Rel)
	}
	if diff := cmp.Diff([]string{"doc.go", "internal/enc/enc.go"}, got); diff != "" {
		t.Errorf("GoFiles mismatch (-want +got):\n%s", diff)
	}
}

func TestSiblingRequires(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("auth", repo.Feature, "ulid")
	f.AddModule("ulid", repo.Foundation)
	// A retired (unlisted) go-x module is an external dependency.
	f.Write("auth/go.mod", "module example.com/x/auth\n\ngo 1.27.0\n\nrequire (\n\texample.com/x/ghost v0.2.0\n\texample.com/x/ulid v0.1.0\n)\n")
	got, err := repo.SiblingRequires(f.Root, f.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string][]string{"auth": {"ulid"}}, got); diff != "" {
		t.Errorf("SiblingRequires mismatch (-want +got):\n%s", diff)
	}
}

func TestLines(t *testing.T) {
	t.Parallel()
	if diff := cmp.Diff([]string{"a", "b"}, repo.Lines("a\n\n  b \n")); diff != "" {
		t.Errorf("Lines mismatch (-want +got):\n%s", diff)
	}
}
