package memory_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
)

const fullNote = "---\n" +
	"name: release-order   # slug\n" +
	"description: \"Release the sibling first: then bump\"\n" +
	"type: feedback\n" +
	"tags: [release, \"go-x\"]\n" +
	"pinned: true\n" +
	"expires: 2027-03-01\n" +
	"# a comment\n" +
	"owner: someone\n" +
	"metadata: { source: dream/2026-12-14 }\n" +
	"aliases:\n" +
	"  - one\n" +
	"  - 'two'\n" +
	"---\n" +
	"The fact. Links: [[other-note]] and [[third]] and [[other-note]].\n"

func TestParseNoteFull(t *testing.T) {
	t.Parallel()
	n, err := memory.ParseNote("dir/release.md", []byte(fullNote))
	if err != nil {
		t.Fatal(err)
	}
	want := memory.Note{
		Path: "dir/release.md", Name: "release-order", Description: "Release the sibling first: then bump",
		Type: "feedback", Tags: []string{"release", "go-x"}, Pinned: true,
		Expires: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), Meta: map[string]string{"source": "dream/2026-12-14"},
		Links: []string{"other-note", "third"},
	}
	if n.Name != want.Name || n.Description != want.Description || n.Type != want.Type || !slices.Equal(n.Tags, want.Tags) ||
		n.Pinned != want.Pinned || !n.Expires.Equal(want.Expires) || n.Meta["source"] != want.Meta["source"] || !slices.Equal(n.Links, want.Links) {
		t.Fatalf("ParseNote = %+v", n)
	}
	if got := string(n.Marshal()); got != fullNote {
		t.Fatalf("unchanged Marshal differs:\n%s", got)
	}
	n.Type = "project"
	n.Tags = append(n.Tags, "new tag")
	got := string(n.Marshal())
	for _, keep := range []string{"name: release-order   # slug\n", "# a comment\n", "owner: someone\n", "  - 'two'\n", "type: project\n", "tags: [release, go-x, new tag]\n"} {
		if !strings.Contains(got, keep) {
			t.Errorf("Marshal after edit lacks %q:\n%s", keep, got)
		}
	}
	again, err := memory.ParseNote(n.Path, []byte(got))
	if err != nil || again.Type != "project" || len(again.Tags) != 3 {
		t.Fatalf("re-parse = %+v, %v", again, err)
	}
	n.Pinned = false
	n.Meta = nil
	got = string(n.Marshal())
	if strings.Contains(got, "pinned") || strings.Contains(got, "metadata") {
		t.Fatalf("cleared keys still written:\n%s", got)
	}
}

func TestParseNoteDefaults(t *testing.T) {
	t.Parallel()
	n, err := memory.ParseNote("notes/plain.md", []byte("\n## A heading here\n\nbody\n"))
	if err != nil {
		t.Fatal(err)
	}
	if n.Name != "plain" || n.Description != "A heading here" {
		t.Fatalf("defaults = %q, %q", n.Name, n.Description)
	}
	if got := string(n.Marshal()); got != "\n## A heading here\n\nbody\n" {
		t.Fatalf("Marshal of a plain note = %q", got)
	}
	n.Type = "insight"
	if got := string(n.Marshal()); got != "---\ntype: insight\n---\n\n## A heading here\n\nbody\n" {
		t.Fatalf("Marshal with a new key = %q", got)
	}
	other, err := memory.ParseNote("data.json", []byte("{\"a\": 1}"))
	if err != nil || other.Body != "{\"a\": 1}" || string(other.Marshal()) != "{\"a\": 1}" {
		t.Fatalf("non-Markdown file = %+v, %v", other, err)
	}
	sib, err := memory.ParseNote("a/b~ses.md", []byte("x\n"))
	if err != nil || sib.Conflict != "a/b.md" {
		t.Fatalf("sibling name = %+v, %v", sib, err)
	}
}

func TestNoteMarshalNew(t *testing.T) {
	t.Parallel()
	n := &memory.Note{
		Path: "x.md", Name: "custom", Description: "true", Type: "user", Tags: []string{"a,b", "c"},
		Expires: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC), Conflict: "y.md",
		Meta: map[string]string{"z": "1", "a": "line\nbreak"}, Body: "body\n",
	}
	got := string(n.Marshal())
	want := "---\nname: custom\ndescription: \"true\"\ntype: user\ntags: [\"a,b\", c]\nexpires: 2027-01-02T03:04:05Z\nconflict: y.md\nmetadata:\n  a: \"line\\nbreak\"\n  z: \"1\"\n---\nbody\n"
	if got != want {
		t.Fatalf("Marshal =\n%s\nwant\n%s", got, want)
	}
	back, err := memory.ParseNote("x.md", []byte(got))
	if err != nil || back.Description != "true" || back.Tags[0] != "a,b" || back.Meta["a"] != "line\nbreak" || back.Meta["z"] != "1" {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
}

func TestParseNoteErrors(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"unterminated":   "---\nname: x\n",
		"no colon":       "---\njust text\n---\n",
		"indented":       "---\n  name: x\n---\n",
		"repeated":       "---\nname: x\nname: y\n---\n",
		"anchor":         "---\nname: &a x\n---\n",
		"block scalar":   "---\ndescription: |\n  text\n---\n",
		"nested":         "---\ntags: [a, [b]]\n---\n",
		"bad pinned":     "---\npinned: maybe\n---\n",
		"bad expires":    "---\nexpires: soon\n---\n",
		"tags map":       "---\ntags: {a: b}\n---\n",
		"meta list":      "---\nmetadata: [a]\n---\n",
		"name list":      "---\nname: [a]\n---\n",
		"bad escape":     "---\nname: \"a\\q\"\n---\n",
		"open quote":     "---\nname: 'abc\n---\n",
		"tail":           "---\nname: \"a\" b\n---\n",
		"plain colon":    "---\nname: a: b\n---\n",
		"mixed block":    "---\nx:\n  - a\n  b: c\n---\n",
		"empty item":     "---\ntags: [a, ]\n---\n",
		"unterminated [": "---\ntags: [a, b\n---\n",
		"tab indent":     "---\nx:\n\t- a\n---\n",
	}
	for name, in := range tests {
		if _, err := memory.ParseNote("n.md", []byte(in)); !errors.Is(err, memory.ErrInvalidNote) {
			t.Errorf("%s: err = %v, want ErrInvalidNote", name, err)
		}
	}
	if _, err := memory.ParseNote("n.md", []byte{0xff}); !errors.Is(err, memory.ErrInvalidContent) {
		t.Errorf("non-UTF-8: %v", err)
	}
}

func TestParseNoteForms(t *testing.T) {
	t.Parallel()
	in := "---\nempty:\nquoted: 'it''s'\ndq: \"tab\\there \\x41\"\nlist: []\nmap:\n  k: v # note\nflow: {a: \"1\", b: x}\ntags: single\ndescription:\n---\nbody"
	n, err := memory.ParseNote("n.md", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(n.Tags, []string{"single"}) || n.Description != "" {
		t.Fatalf("forms = %+v", n)
	}
	if string(n.Marshal()) != in {
		t.Fatal("round trip changed the note")
	}
}

func FuzzParseNote(f *testing.F) {
	f.Add([]byte(fullNote))
	f.Add([]byte("---\ntags: [a, 'b''c', \"d\\n\"]\nmetadata:\n  x: y\n---\nbody [[link]]"))
	f.Add([]byte("no frontmatter"))
	f.Fuzz(func(t *testing.T, data []byte) {
		n, err := memory.ParseNote("f.md", data)
		if err != nil {
			return
		}
		if got := n.Marshal(); !bytes.Equal(got, data) {
			t.Fatalf("unchanged round trip differs: %q -> %q", data, got)
		}
		n.Type += "x"
		n.Tags = append(n.Tags, "t")
		n.Meta = map[string]string{"k": n.Name}
		out := n.Marshal()
		back, err := memory.ParseNote("f.md", out)
		if err != nil {
			t.Fatalf("re-parse of %q: %v", out, err)
		}
		if back.Type != n.Type || !slices.Equal(back.Tags, n.Tags) || back.Meta["k"] != n.Name {
			t.Fatalf("re-parse lost fields: %+v vs %+v", back, n)
		}
	})
}
