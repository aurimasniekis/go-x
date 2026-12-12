package frontmatter_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings/internal/frontmatter"
)

func TestRender(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		fields []frontmatter.Field
		body   string
		want   string
	}{
		{name: "no fields", body: "hello", want: "hello\n"},
		{name: "empty", want: ""},
		{name: "body looks like frontmatter", body: "---\nx\n", want: "---\n---\n---\nx\n"},
		{
			name: "fields",
			fields: []frontmatter.Field{
				{Key: "name", Value: "a: b # c"},
				{Key: "tools", Value: []string{"Read", "Bash(git *)"}},
				{Key: "maxTurns", Value: 3},
				{Key: "hooks", Value: map[string]any{"Stop": []any{}}},
			},
			body: "prompt\n",
			want: "---\nname: \"a: b # c\"\ntools: [\"Read\",\"Bash(git *)\"]\nmaxTurns: 3\nhooks: {\"Stop\":[]}\n---\nprompt\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := frontmatter.Render(tt.fields, tt.body)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Fatalf("Render =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestRenderErrors(t *testing.T) {
	t.Parallel()
	if _, err := frontmatter.Render([]frontmatter.Field{{Key: "a b", Value: 1}}, ""); !errors.Is(err, frontmatter.ErrKey) {
		t.Fatalf("bad key: %v", err)
	}
	if _, err := frontmatter.Render([]frontmatter.Field{{Key: "", Value: 1}}, ""); !errors.Is(err, frontmatter.ErrKey) {
		t.Fatalf("empty key: %v", err)
	}
	if _, err := frontmatter.Render([]frontmatter.Field{{Key: "a", Value: make(chan int)}}, ""); err == nil {
		t.Fatal("unencodable value accepted")
	}
}

// FuzzRender checks that the frontmatter block is "---", one
// "key: <JSON>" line per field and "---", and that the body follows
// unchanged, whatever the strings hold.
func FuzzRender(f *testing.F) {
	f.Add("name", "value", "body")
	f.Add("k", "---\nnot: closed", "---\n")
	f.Add("k", " line\x00sep", "")
	f.Fuzz(func(t *testing.T, key, value, body string) {
		out, err := frontmatter.Render([]frontmatter.Field{{Key: key, Value: value}, {Key: "list", Value: []string{value}}}, body)
		if err != nil {
			if !errors.Is(err, frontmatter.ErrKey) {
				t.Fatalf("unexpected error %v", err)
			}
			return
		}
		lines := strings.SplitN(string(out), "\n", 5)
		if len(lines) < 5 || lines[0] != "---" || lines[3] != "---" {
			t.Fatalf("malformed block %q", out)
		}
		gotKey, raw, ok := strings.Cut(lines[1], ": ")
		var got string
		if !ok || gotKey != key || json.Unmarshal([]byte(raw), &got) != nil {
			t.Fatalf("line %q does not hold key %q and a JSON value", lines[1], key)
		}
		if !strings.HasPrefix(lines[2], "list: [") {
			t.Fatalf("line %q", lines[2])
		}
		wantBody := body
		if body != "" && !strings.HasSuffix(body, "\n") {
			wantBody += "\n"
		}
		if lines[4] != wantBody {
			t.Fatalf("body %q, want %q", lines[4], wantBody)
		}
	})
}
