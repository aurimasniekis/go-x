package shquote_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/hostexec/internal/shquote"
)

// FuzzQuote checks that every NUL-free string survives a round trip
// through Quote, both in a pure-Go parser and in the local /bin/sh.
func FuzzQuote(f *testing.F) {
	for _, s := range []string{"", "a", "a b", "it's", "''", "$x", "`x`", "\\", "\n", "-", "if", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if strings.IndexByte(s, 0) >= 0 {
			t.Skip("a shell cannot represent NUL")
		}
		q := shquote.Quote(s)
		got, ok := unquote(q)
		if !ok || got != s {
			t.Fatalf("unquote(Quote(%q)) = %q, %v", s, got, ok)
		}
		if sh := printShell(t, s); sh != s {
			t.Fatalf("sh read Quote(%q) back as %q", s, sh)
		}
	})
}
