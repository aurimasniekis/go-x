package toml_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/codex/settings/internal/toml"
)

func TestValue(t *testing.T) {
	t.Parallel()
	u := uint64(1) << 63
	tests := []struct {
		name string
		in   any
		want string
		err  bool
	}{
		{"string", "hello", `"hello"`, false},
		{"empty string", "", `""`, false},
		{"quote and backslash", `a"b\c`, `"a\"b\\c"`, false},
		{"newline tab", "a\nb\tc\r", `"a\nb\tc\r"`, false},
		{"control", "\x00\x7f\b\f", `"\u0000\u007F\b\f"`, false},
		{"unicode", "héllo ✓", `"héllo ✓"`, false},
		{"bad utf8", "\xff", "", true},
		{"true", true, "true", false},
		{"int", 42, "42", false},
		{"negative int64", int64(-7), "-7", false},
		{"uint", uint8(200), "200", false},
		{"uint overflow", u, "", true},
		{"float", 1.5, "1.5", false},
		{"whole float", 2.0, "2.0", false},
		{"exponent float", 1e30, "1e+30", false},
		{"nan", nanValue(), "nan", false},
		{"string slice", []string{"a", "b c"}, `["a", "b c"]`, false},
		{"empty slice", []string{}, "[]", false},
		{"mixed slice", []any{1, "x", true}, `[1, "x", true]`, false},
		{"array", [2]int{1, 2}, "[1, 2]", false},
		{"map", map[string]any{"b": 1, "a": "x"}, `{ a = "x", b = 1 }`, false},
		{"map quoted key", map[string]string{"a.b": "x"}, `{ "a.b" = "x" }`, false},
		{"empty map", map[string]string{}, "{}", false},
		{"pointer", new("p"), `"p"`, false},
		{"nil", nil, "", true},
		{"nil pointer", (*string)(nil), "", true},
		{"nil in slice", []any{nil}, "", true},
		{"struct", struct{}{}, "", true},
		{"int map key", map[int]string{1: "a"}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := toml.Value(tt.in)
			if tt.err {
				if !errors.Is(err, toml.ErrUnsupported) {
					t.Fatalf("Value(%v) error = %v, want ErrUnsupported", tt.in, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Value(%v) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestStringControlRoundTrip(t *testing.T) {
	t.Parallel()
	// A TOML basic string needs a single-backslash escape for control bytes.
	got, err := toml.String("\x01")
	if err != nil {
		t.Fatal(err)
	}
	if want := "\"" + string(rune(92)) + "u0001\""; got != want {
		t.Fatalf("String(0x01) = %s, want %s", got, want)
	}
}

func TestInf(t *testing.T) {
	t.Parallel()
	for in, want := range map[float64]string{posInf(): "inf", -posInf(): "-inf"} {
		if got, err := toml.Value(in); err != nil || got != want {
			t.Errorf("Value(%v) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestKeys(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		segs []string
		want string
		err  bool
	}{
		{"bare", []string{"mcp_servers", "my-srv"}, "mcp_servers.my-srv", false},
		{"dot quoted", []string{"a", "b.c"}, `a."b.c"`, false},
		{"space quoted", []string{"a b"}, `"a b"`, false},
		{"empty segment", []string{"a", ""}, `a.""`, false},
		{"none", nil, "", true},
		{"bad utf8", []string{"\xff"}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := toml.DottedKey(tt.segs...)
			if (err != nil) != tt.err || got != tt.want {
				t.Fatalf("DottedKey(%q) = %q, %v; want %q (err %v)", tt.segs, got, err, tt.want, tt.err)
			}
		})
	}
}

func FuzzString(f *testing.F) {
	f.Add("a\"b")
	f.Add("\x00\n")
	f.Fuzz(func(t *testing.T, s string) {
		got, err := toml.String(s)
		if err != nil {
			return
		}
		if len(got) < 2 || got[0] != '"' || got[len(got)-1] != '"' {
			t.Fatalf("String(%q) = %q: not quoted", s, got)
		}
		for _, r := range got {
			if r == '\n' || r == '\r' {
				t.Fatalf("String(%q) = %q: raw line break", s, got)
			}
		}
	})
}

func nanValue() float64 { z := 0.0; return z / z }

func posInf() float64 { z := 0.0; return 1 / z }
