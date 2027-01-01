package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/scripts/internal/integration"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

func TestIntegrationCommand(t *testing.T) {
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.AddModule("web", repo.Feature)
	f.Write(integration.ListFile, `{"suites":[{"module":"ulid","suite":"unit","run":"^TestIntegration","require":["TestIntegrationA"]}]}`)
	base := f.Commit("modules")

	const all = `[{"module":"ulid","suite":"unit"}]` + "\n"
	list := func(wantOut string, args ...string) {
		t.Helper()
		if code, out, errOut := gox(t, f, append([]string{"integration", "--list"}, args...)...); code != 0 || out != wantOut {
			t.Errorf("list %v = %d, %q, %q; want %q", args, code, out, errOut, wantOut)
		}
	}
	list(all)
	f.Write("web/x.go", "package web\n")
	f.Commit("web")
	list("[]\n", "--base", base)
	f.Write("ulid/x_test.go", "//go:build integration\n\npackage ulid_test\n\nimport \"testing\"\n\n"+
		"func TestIntegrationA(t *testing.T) { t.Skip() }\n")
	f.Commit("ulid")
	list(all, "--base", base)
	list(all, "--base", "0000000000000000000000000000000000000000")

	if code, _, errOut := gox(t, f, "integration", "--module", "web"); code != 2 || !strings.Contains(errOut, "no suite matches") {
		t.Errorf("unknown suite: %d, %q", code, errOut)
	}
	t.Setenv("GOWORK", "off")
	summary := filepath.Join(t.TempDir(), "summary.md")
	code, out, errOut := gox(t, f, "integration", "--summary", summary)
	data, err := os.ReadFile(summary)
	if code != 1 || err != nil || !strings.Contains(string(data), "ulid unit: not verified") {
		t.Errorf("run = %d, %v\n%s\n%s\nsummary: %s", code, err, out, errOut, data)
	}
}
