package memory_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/llm/memory"
)

func TestBuildIndexAndRender(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"a.md":         {Data: []byte("---\nname: alpha\ndescription: First note\npinned: true\n---\nPinned body [[beta]].\n")},
		"b/beta.md":    {Data: []byte("# Beta heading\n")},
		"b/beta~s1.md": {Data: []byte("---\nconflict: b/beta.md\n---\n# Beta other\n")},
		"c.md":         {Data: []byte("---\nname: alpha\n---\nduplicate\n")},
		"d.md":         {Data: []byte("---\nname: [bad\n---\n")},
		"e.md":         {Data: []byte("")},
		"MEMORY.md":    {Data: []byte("generated")},
		".hidden/x.md": {Data: []byte("x")},
		"notes.txt":    {Data: []byte("not markdown")},
	}
	ix, err := memory.BuildIndex(fsys)
	if err != nil {
		t.Fatal(err)
	}
	var paths, problems []string
	for _, n := range ix.Notes {
		paths = append(paths, n.Path)
	}
	for _, p := range ix.Problems {
		problems = append(problems, p.Kind+":"+p.Path)
	}
	if strings.Join(paths, ",") != "a.md,b/beta.md,b/beta~s1.md,c.md,d.md,e.md" {
		t.Fatalf("notes = %v", paths)
	}
	if strings.Join(problems, ",") != "duplicate-name:c.md,invalid:d.md,no-description:e.md" {
		t.Fatalf("problems = %v", problems)
	}
	got := memory.Render(ix, memory.RenderOptions{})
	want := "# Memory\n\n> " + memory.DefaultPreamble + "\n\n" +
		"## Pinned\n\n### alpha (a.md)\n\nPinned body [[beta]].\n\n" +
		"## Notes\n\n" +
		"- [beta](b/beta.md) — Beta heading\n" +
		"- [beta~s1](b/beta~s1.md) — Beta other (conflict sibling of b/beta.md)\n" +
		"- [alpha](c.md) — duplicate\n" +
		"- [d](d.md)\n" +
		"- [e](e.md)\n"
	if got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
	short := memory.Render(ix, memory.RenderOptions{MaxBytes: 200, Preamble: "-", Title: "T", OmitPinned: true})
	if len(short) > 200 || !strings.HasPrefix(short, "# T\n\n## Notes\n") || !strings.Contains(short, "more entries not shown") {
		t.Fatalf("short Render = %q", short)
	}
	if all := memory.Render(ix, memory.RenderOptions{MaxBytes: -1, OmitPinned: true}); !strings.Contains(all, "- [alpha](a.md) — First note\n") {
		t.Fatalf("OmitPinned Render = %q", all)
	}
}

func TestScope(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", "a//b", "A", "-a", "a/" + strings.Repeat("x", 65), "a/b/c/d/e/f/g/h/i", "a b", ".gc"} {
		if _, err := memory.ParseScope(bad); err == nil {
			t.Errorf("ParseScope(%q) succeeded", bad)
		}
	}
	sc, err := memory.ParseScope("project/go-x/role/planner_1.v2")
	if err != nil || sc.String() != "project/go-x/role/planner_1.v2" {
		t.Fatalf("ParseScope = %v, %v", sc, err)
	}
	defer func() {
		if recover() == nil {
			t.Error("MustParseScope did not panic")
		}
	}()
	memory.MustParseScope("Bad")
}
