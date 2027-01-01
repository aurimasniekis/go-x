package document_test

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/policy/core/internal/document"
)

// positionDocuments write the value of "w" in every style.
var positionDocuments = []string{
	"w: alpha beta gamma",
	"w: alpha\n  beta\n\n  gamma",
	"{é: 日本語, w: 'it''s ünï beta'}",
	"w: 'alpha\n   beta''s\n\n   gamma'",
	"w: \"é\\t日 \\\"q\\\" \\x41\u00e9\U0001F600 z\"",
	"w: \"alpha \\\n   beta\\\n   \\ gamma\\n delta\n   end\"",
	"w: |\n  é first\n    indented 日本 second\n\n  third\nx: 1",
	"w: |2-  # a comment with alpha\n     deeper\n  back\n",
	"w: >\n  alpha\n  beta\n\n    gamma delta\n  end\n",
	"- a\n- w: |+\n      é\n      beta\n\n",
	"w: |\r\n  alpha\r\n  beta\r\n",
	"\xef\xbb\xbfw: alpha",
	`{"é":"日本","w":"a\"b\\c \ud83d\ude00é e"}`,
	"w: |\r  alpha\r  beta\r",
	"w: alpha\r\n  beta\r\n",
	"w: \"alpha          \n\n          beta \\x20  \\x20   gamma\"",
	"w:\n  - ü\n",
	"? w\n: |\n  alpha\n",
}

// nodes returns the strings of a tree.
func nodes(n *document.Node) []*document.Node {
	var out []*document.Node
	if n == nil {
		return nil
	}
	if n.Kind == document.String {
		out = append(out, n)
	}
	for _, m := range n.Members {
		out = append(out, nodes(m.Value)...)
	}
	for _, e := range n.Elements {
		out = append(out, nodes(e)...)
	}
	return out
}

// checkPositions verifies every position InString is sure of: the document has
// that character there, or the escape that writes it. It returns how many
// characters of the strings it could and could not place.
func checkPositions(t *testing.T, data []byte, tree *document.Tree) (placed, lost int) {
	t.Helper()
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", string(rune(0x85)), "\n",
		string(rune(0x2028)), "\n", string(rune(0x2029)), "\n").Replace(text)
	lines := strings.Split(text, "\n")
	for _, n := range nodes(tree.Root) {
		line, column := 1, 1
		for _, want := range n.Text {
			l, c, ok := tree.InString(n, line, column)
			switch {
			case unicode.IsSpace(want):
			case !ok:
				lost++
			default:
				placed++
				at := []rune(lines[l-1])
				if c > len(at) || at[c-1] != want && at[c-1] != '\\' && (at[c-1] != '\'' || want != '\'') {
					t.Errorf("%q: %q of %q is not at %d:%d", data, want, n.Text, l, c)
				}
			}
			column++
			if want == '\n' {
				line, column = line+1, 1
			}
		}
	}
	return placed, lost
}

func TestInString(t *testing.T) {
	t.Parallel()
	for _, source := range positionDocuments {
		data := []byte(source)
		read := document.YAMLTree
		if strings.HasPrefix(source, `{"`) {
			read = document.JSONTree
		}
		tree, problems := read(data)
		if len(problems) > 0 {
			t.Fatalf("%q: %+v", source, problems)
		}
		placed, lost := checkPositions(t, data, tree)
		if placed == 0 || lost > 0 {
			t.Errorf("%q: %d placed, %d lost", source, placed, lost)
		}
	}
}

func TestInStringEnds(t *testing.T) {
	t.Parallel()
	tree, _ := document.YAMLTree([]byte("w: |\n  ab\n  cd\n"))
	_, _, node := tree.Find("/w")
	for _, tt := range []struct {
		line, column, wantLine, wantColumn int
		ok                                 bool
	}{
		{1, 1, 2, 3, true},
		{2, 2, 3, 4, true},
		{1, 3, 2, 5, true},
		{0, 1, 0, 0, false},
		{1, 9, 0, 0, false},
		{9, 1, 0, 0, false},
	} {
		line, column, ok := tree.InString(node, tt.line, tt.column)
		if line != tt.wantLine || column != tt.wantColumn || ok != tt.ok {
			t.Errorf("InString(%d, %d) = %d, %d, %t", tt.line, tt.column, line, column, ok)
		}
	}
	var none *document.Tree
	if _, _, ok := none.InString(node, 1, 1); ok {
		t.Error("a nil tree has positions")
	}
}

// InString says so when the document does not write the value it was given.
func TestInStringMismatch(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"w: abc", "w: 'abc'", "w: \"a\\x62c\"", "w: |\n  abc\n"} {
		tree, _ := document.YAMLTree([]byte(source))
		_, _, node := tree.Find("/w")
		changed := *node
		changed.Text = "axc"
		if line, column, ok := tree.InString(&changed, 1, 3); ok {
			t.Errorf("%q: %d:%d", source, line, column)
		}
	}
}

// A long run of spaces is passed over once, however many the value has.
func TestInStringManySpaces(t *testing.T) {
	t.Parallel()
	spaces := strings.Repeat(" ", 100000)
	tree, _ := document.YAMLTree([]byte("w: \"" + strings.Repeat("a"+spaces+"\n", 4) + "b\""))
	_, _, node := tree.Find("/w")
	if line, column, ok := tree.InString(node, 1, len(node.Text)); !ok || line != 5 || column != 1 {
		t.Errorf("%d:%d %t", line, column, ok)
	}
}

func TestFind(t *testing.T) {
	t.Parallel()
	tree, _ := document.JSONTree([]byte("{\n \"a/b~\": [1, {\"c\": 2}]\n}"))
	for pointer, want := range map[string][2]int{
		"": {1, 1}, "/a~1b~0": {2, 10}, "/a~1b~0/1/c": {2, 20}, "/a~1b~0/7": {2, 10}, "/missing/deeper": {1, 1},
	} {
		if line, column, _ := tree.Find(pointer); line != want[0] || column != want[1] {
			t.Errorf("Find(%q) = %d:%d", pointer, line, column)
		}
	}
	if document.Pointer("/x", "a/b~") != "/x/a~1b~0" {
		t.Error("Pointer does not escape")
	}
}

// wantProblem checks the first problem.
func wantProblem(t *testing.T, name string, got []document.Problem, line, column int, message string) {
	t.Helper()
	if len(got) == 0 || got[0].Line != line || got[0].Column != column || got[0].Message != message {
		t.Errorf("%s: %+v", name, got)
	}
}

func TestYAMLTreeProblems(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, data   string
		line, column int
		message      string
	}{
		{"empty", "", 0, 0, "empty YAML document"},
		{"scanner", "a: 1\nb: 'x\n", 2, 0, "found unexpected end of stream"},
		{"parser", "a:\n  b: 1\n c: 2\n", 0, 0, "did not find expected key"},
		{"two documents", "a: 1\n---\nb: 2\n", 2, 1, "only one YAML document is allowed"},
		{"anchor", "a: &x 1\n", 1, 4, "anchors and aliases are not allowed"},
		{"unknown anchor", "a: *secret\n", 0, 0, "unknown anchor"},
		{"tag", "a: !!str 1\n", 1, 4, "explicit tags are not allowed"},
		{"merge", "<<: {a: 1}\n", 1, 1, "merge keys are not allowed"},
		{"key", "1: 2\n", 1, 1, "keys must be strings"},
		{"duplicate", "a: 1\na: 2\n", 2, 1, "duplicate key"},
		{"octal", "a: 010\n", 1, 4, "this is not a plain decimal integer in range; quote it if it is text"},
		{"infinity", "a: .inf\n", 1, 4, "this is not a plain finite number; quote it if it is text"},
		{"date", "a: 2024-01-01\n", 1, 4, "this would not be read as text; quote it"},
		{"deep", "a: " + strings.Repeat("[", 70) + strings.Repeat("]", 70), 1, 68, "nested too deeply"},
		{"too large", strings.Repeat(" ", document.MaxBytes+1), 0, 0, "the document is over 1048576 bytes"},
	} {
		_, problems := document.YAMLTree([]byte(tt.data))
		wantProblem(t, tt.name, problems, tt.line, tt.column, tt.message)
	}
}

func TestJSONTreeProblems(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, data   string
		line, column int
		message      string
	}{
		{"syntax", "{\n \"é\": nope}", 2, 8, "this is not valid JSON"},
		{"duplicate", "{\"a\":1,\n\"a\":2}", 2, 1, "duplicate member name"},
		{"second value", "{} {}", 1, 4, "only one JSON value is allowed"},
		{"truncated", "[1,", 1, 4, "this is not valid JSON"},
		{"deep", strings.Repeat("[", 70), 1, 66, "nested too deeply"},
		{"too large", strings.Repeat(" ", document.MaxBytes+1), 0, 0, "the document is over 1048576 bytes"},
	} {
		tree, problems := document.JSONTree([]byte(tt.data))
		if tree != nil || len(problems) != 1 {
			t.Errorf("%s: %+v", tt.name, problems)
		}
		wantProblem(t, tt.name, problems, tt.line, tt.column, tt.message)
	}
}

func TestClean(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 2000)
	got := document.Clean(document.Problem{Policy: "a" + string(rune(0x202e)) + "b\n", Message: long})
	if got.Policy != "a\\"+"u202eb\\n" {
		t.Errorf("policy %q", got.Policy)
	}
	if !utf8.ValidString(got.Message) || len(got.Message) > 1100 || !strings.HasSuffix(got.Message, "...") {
		t.Errorf("message of %d bytes", len(got.Message))
	}
}

func FuzzInString(f *testing.F) {
	for _, source := range positionDocuments {
		f.Add([]byte(source))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if !utf8.Valid(data) {
			return
		}
		for _, read := range []func([]byte) (*document.Tree, []document.Problem){document.YAMLTree, document.JSONTree} {
			if tree, problems := read(data); tree != nil && len(problems) == 0 {
				checkPositions(t, data, tree)
			}
		}
	})
}
