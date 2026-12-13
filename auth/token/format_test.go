package token_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
)

func TestNewFormat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, app, kind string
		want            string
		wantErr         bool
	}{
		{"simple", "acme", "at", "acme_at_", false},
		{"digits after letter", "app2", "pat1", "app2_pat1_", false},
		{"single letters", "a", "b", "a_b_", false},
		{"max length", strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("a", 32) + "_" + strings.Repeat("b", 32) + "_", false},
		{"empty app", "", "at", "", true},
		{"empty kind", "acme", "", "", true},
		{"too long", strings.Repeat("a", 33), "at", "", true},
		{"upper case", "Acme", "at", "", true},
		{"leading digit", "1acme", "at", "", true},
		{"underscore", "ac_me", "at", "", true},
		{"dash", "acme", "a-t", "", true},
		{"non-ASCII", "acmé", "at", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, err := token.NewFormat(c.app, c.kind)
			if c.wantErr {
				if !errors.Is(err, token.ErrInvalidFormat) {
					t.Fatalf("NewFormat(%q, %q) error = %v, want ErrInvalidFormat", c.app, c.kind, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewFormat(%q, %q): %v", c.app, c.kind, err)
			}
			if f.Prefix() != c.want {
				t.Errorf("Prefix() = %q, want %q", f.Prefix(), c.want)
			}
			if f.Len() != len(c.want)+token.EncodedSecretLen {
				t.Errorf("Len() = %d", f.Len())
			}
		})
	}
}

func TestMustFormatPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("MustFormat with an invalid app did not panic")
		}
	}()
	token.MustFormat("Bad", "at")
}

func TestFormatNewAndCheck(t *testing.T) {
	t.Parallel()
	f := token.MustFormat("acme", "at")
	seen := map[string]bool{}
	for range 100 {
		raw, err := f.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Check(raw); err != nil {
			t.Fatalf("Check(New()) = %v", err)
		}
		if seen[raw] {
			t.Fatal("New returned a repeated token")
		}
		seen[raw] = true
	}
	if got := f.String(); got != "acme_at_..." {
		t.Errorf("String() = %q", got)
	}
}

func TestFormatNewDeterministic(t *testing.T) {
	t.Parallel()
	f := token.MustFormat("acme", "at")
	raw, err := f.New(bytes.NewReader(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if want := "acme_at_" + strings.Repeat("A", 43); raw != want {
		t.Errorf("New(zeros) = %q, want %q", raw, want)
	}
	raw, err = f.New(bytes.NewReader(bytes.Repeat([]byte{0xff}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	if want := "acme_at_" + strings.Repeat("_", 42) + "8"; raw != want {
		t.Errorf("New(0xff...) = %q, want %q", raw, want)
	}
	if _, err := f.New(bytes.NewReader(make([]byte, 31))); err == nil {
		t.Error("New with a short reader succeeded")
	}
}

func TestFormatCheck(t *testing.T) {
	t.Parallel()
	f := token.MustFormat("acme", "at")
	body := strings.Repeat("Ab-_", 10) + "xyA" // 43 chars, last char 'A' (0)
	cases := []struct {
		name string
		raw  string
		ok   bool
	}{
		{"valid", "acme_at_" + body, true},
		{"empty", "", false},
		{"prefix only", "acme_at_", false},
		{"one short", "acme_at_" + body[1:], false},
		{"one long", "acme_at_" + body + "A", false},
		{"other kind", "acme_rt_" + body, false},
		{"other app", "acmf_at_" + body, false},
		{"upper prefix", "ACME_AT_" + body, false},
		{"padding", "acme_at_" + body[:42] + "=", false},
		{"standard base64 plus", "acme_at_+" + body[1:], false},
		{"standard base64 slash", "acme_at_/" + body[1:], false},
		{"space", "acme_at_ " + body[1:], false},
		{"non-canonical last char", "acme_at_" + body[:42] + "B", false},
		{"canonical last char E", "acme_at_" + body[:42] + "E", true},
		{"non-ASCII", "acme_at_é" + body[2:], false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := f.Check(c.raw)
			if c.ok != (err == nil) {
				t.Fatalf("Check(%q) = %v, want ok=%v", c.raw, err, c.ok)
			}
			if err != nil {
				if !errors.Is(err, token.ErrMalformed) {
					t.Errorf("error %v does not wrap ErrMalformed", err)
				}
				if len(c.raw) > 8 && strings.Contains(err.Error(), c.raw[8:]) {
					t.Errorf("error %q contains the token", err)
				}
			}
		})
	}
}

func TestZeroFormat(t *testing.T) {
	t.Parallel()
	var f token.Format
	if _, err := f.New(nil); !errors.Is(err, token.ErrInvalidFormat) {
		t.Errorf("New = %v, want ErrInvalidFormat", err)
	}
	if err := f.Check("x"); !errors.Is(err, token.ErrInvalidFormat) {
		t.Errorf("Check = %v, want ErrInvalidFormat", err)
	}
	if f.Prefix() != "" {
		t.Errorf("Prefix = %q", f.Prefix())
	}
}

func TestHint(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"acme_at_abcdWXYZ": "WXYZ", "abcd": "abcd", "abc": "", "": ""}
	for in, want := range cases {
		if got := token.Hint(in); got != want {
			t.Errorf("Hint(%q) = %q, want %q", in, got, want)
		}
	}
}
