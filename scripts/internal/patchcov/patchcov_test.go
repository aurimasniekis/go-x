package patchcov_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/scripts/internal/patchcov"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

const profile = `mode: atomic
example.com/x/ulid/ulid.go:10.20,12.2 2 5
example.com/x/ulid/ulid.go:14.20,16.10 1 0
example.com/x/ulid/ulid.go:16.10,18.3 1 3
other.org/y/z.go:1.1,2.2 1 1
example.com/x/examples/hello/main.go:5.1,6.2 1 0
`

const diff = `diff --git a/ulid/ulid.go b/ulid/ulid.go
--- a/ulid/ulid.go
+++ b/ulid/ulid.go
@@ -9,0 +10,3 @@ func x() {
@@ -20 +16 @@ func y() {
@@ -30,2 +30,0 @@ removed lines only
diff --git a/ulid/ulid_test.go b/ulid/ulid_test.go
--- a/ulid/ulid_test.go
+++ b/ulid/ulid_test.go
@@ -1,0 +1,5 @@
diff --git a/ulid/README.md b/ulid/README.md
+++ b/ulid/README.md
@@ -1,0 +1,2 @@
diff --git a/web/gone.go b/web/gone.go
+++ /dev/null
@@ -1,3 +0,0 @@
`

func TestParseAndCompute(t *testing.T) {
	t.Parallel()
	p, err := patchcov.ParseProfiles("example.com/x", strings.NewReader(profile))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p["examples/hello/main.go"]; ok {
		t.Error("ParseProfiles kept a file of an example")
	}
	changed, err := patchcov.ParseDiff(strings.NewReader(diff))
	if err != nil {
		t.Fatal(err)
	}
	if want := (patchcov.ChangedLines{"ulid/ulid.go": {10, 11, 12, 16}}); !cmp.Equal(want, changed) {
		t.Errorf("ParseDiff = %v, want %v", changed, want)
	}
	res := patchcov.Compute(p, changed)
	// Lines 10-12 are in a covered block; line 16 is shared by an
	// uncovered and a covered block, so it counts as uncovered.
	want := patchcov.Result{Files: []patchcov.FileResult{{File: "ulid/ulid.go", Covered: 3, Uncovered: []int{16}}}}
	if diff := cmp.Diff(want, res); diff != "" {
		t.Errorf("Compute mismatch (-want +got):\n%s", diff)
	}
	if covered, total := res.Totals(); covered != 3 || total != 4 || res.Percent() != 75 {
		t.Errorf("Totals = %d/%d, Percent = %v", covered, total, res.Percent())
	}
	md := patchcov.Markdown(res, 80)
	for _, w := range []string{"❌ **75.0%** of 4", "| `ulid/ulid.go` | 3/4 | 16 |"} {
		if !strings.Contains(md, w) {
			t.Errorf("Markdown missing %q:\n%s", w, md)
		}
	}
}

func TestNoCoverableChanges(t *testing.T) {
	t.Parallel()
	res := patchcov.Compute(patchcov.Profiles{}, patchcov.ChangedLines{"ulid/x.go": {1}})
	if res.Percent() != 100 || !strings.Contains(patchcov.Markdown(res, 80), "✅ **100.0%** of 0") {
		t.Errorf("empty result: %v %q", res.Percent(), patchcov.Markdown(res, 80))
	}
}

func TestMarkdownRanges(t *testing.T) {
	t.Parallel()
	res := patchcov.Result{Files: []patchcov.FileResult{{File: "a.go", Covered: 1, Uncovered: []int{3, 4, 5, 9, 11, 12}}}}
	if md := patchcov.Markdown(res, 10); !strings.Contains(md, "| 3-5, 9, 11-12 |") {
		t.Errorf("ranges not collapsed:\n%s", md)
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"nocolon", "a.go:1.1,2.2 1", "a.go:1.1-2.2 1 1", "a.go:x.1,2.2 1 1"} {
		if _, err := patchcov.ParseProfiles("example.com/x", strings.NewReader(bad)); err == nil {
			t.Errorf("ParseProfiles(%q) succeeded", bad)
		}
	}
	for _, bad := range []string{"+++ b/a.go\n@@ -1 x @@\n", "+++ b/a.go\n@@ -1 +y @@\n", "+++ b/a.go\n@@ -1 +1,z @@\n"} {
		if _, err := patchcov.ParseDiff(strings.NewReader(bad)); err == nil {
			t.Errorf("ParseDiff(%q) succeeded", bad)
		}
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.Write("ulid/ulid.go", "package ulid\n\nfunc A() int {\n\treturn 1\n}\n")
	base := f.Commit("base")
	f.Write("ulid/ulid.go", "package ulid\n\nfunc A() int {\n\treturn 1\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	f.Commit("add B")
	prof := filepath.Join(t.TempDir(), "c.out")
	content := "mode: set\nexample.com/x/ulid/ulid.go:3.14,5.2 1 1\nexample.com/x/ulid/ulid.go:7.14,9.2 1 0\n"
	if err := os.WriteFile(prof, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := patchcov.Run(t.Context(), f.Root, "example.com/x", base, []string{prof})
	if err != nil {
		t.Fatal(err)
	}
	if covered, total := res.Totals(); covered != 0 || total != 3 {
		t.Errorf("Totals = %d/%d, want 0/3 (B is uncovered)", covered, total)
	}
	if _, err := patchcov.Run(t.Context(), f.Root, "example.com/x", base, []string{"/nonexistent"}); err == nil {
		t.Error("missing profile accepted")
	}
}
