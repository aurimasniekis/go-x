package printable_test

import (
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core/internal/printable"
)

func TestText(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ in, want string }{
		"plain":      {`a "b" \c é 漢 😀`, `a "b" \c é 漢 😀`},
		"breaks":     {"a\r\nb\tc", `a\r\nb\tc`},
		"escape":     {"\x1b[2K\x00\x7f", `\x1b[2K\x00\x7f`},
		"C1":         {"\u0085\u009b", `\u0085\u009b`},
		"separators": {"\u2028\u2029\u00a0", `\u2028\u2029\u00a0`},
		"bidi":       {"\u202e\u2066\u200f", `\u202e\u2066\u200f`},
		"zero width": {"\u200b\u200d\ufeff", `\u200b\u200d\ufeff`},
		"blank":      {"\u3164\u034f\ufe0f\u2800\U000e0041", `\u3164\u034f\ufe0f\u2800\U000e0041`},
		"not UTF-8":  {"a\xffb", `a\xffb`},
	} {
		if got := printable.Text(tt.in); got != tt.want {
			t.Errorf("%s: got %s, want %s", name, got, tt.want)
		}
	}
}

func TestJSONKeepsValues(t *testing.T) {
	t.Parallel()
	in := "a\x7f\u009b\u202e\u200b\U000e0041 é"
	data, err := json.Marshal([]string{in})
	if err != nil {
		t.Fatal(err)
	}
	got := printable.JSON(append(data, '\n'))
	if want := `["a\u007f\u009b\u202e\u200b\udb40\udc41 é"]` + "\n"; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
	var back []string
	if err := json.Unmarshal(got, &back); err != nil || back[0] != in {
		t.Errorf("read back %q, %v", back, err)
	}
}

func FuzzText(f *testing.F) {
	f.Add("a\x1b\u202e\xff")
	f.Fuzz(func(t *testing.T, s string) {
		out := printable.Text(s)
		if printable.Text(out) != out {
			t.Fatalf("%q still has something to escape", out)
		}
	})
}
