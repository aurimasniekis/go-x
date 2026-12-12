package shquote_test

import (
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/hostexec/internal/shquote"
)

func TestQuote(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", "''"},
		{"plain", "abc", "abc"},
		{"path", "/usr/bin/env", "/usr/bin/env"},
		{"dash inside", "a-b_c.d", "a-b_c.d"},
		{"leading dash", "-n", "'-n'"},
		{"space", "a b", "'a b'"},
		{"single quote", "it's", `'it'\''s'`},
		{"only quote", "'", `''\'''`},
		{"dollar", "$HOME", "'$HOME'"},
		{"backtick", "`id`", "'`id`'"},
		{"assignment", "A=b", "'A=b'"},
		{"tilde", "~/x", "'~/x'"},
		{"glob", "*", "'*'"},
		{"newline", "a\nb", "'a\nb'"},
		{"reserved", "if", "'if'"},
		{"non ascii", "é", "'é'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := shquote.Quote(tt.in); got != tt.want {
				t.Errorf("Quote(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestJoin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   []string
		want string
	}{
		{"nil", nil, ""},
		{"one", []string{"ls"}, "ls"},
		{"mixed", []string{"echo", "a b", "", "c"}, "echo 'a b' '' c"},
		{"options", []string{"ssh", "-o", "BatchMode=yes", "user@host:22", "~"}, "ssh -o BatchMode=yes user@host:22 '~'"},
		{"assignment first", []string{"A=b", "-x"}, "'A=b' -x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := shquote.Join(tt.in); got != tt.want {
				t.Errorf("Join(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestArg(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", "''"},
		{"option", "-n", "-n"},
		{"assignment", "A=b", "A=b"},
		{"address", "user@host:22", "user@host:22"},
		{"reserved", "if", "if"},
		{"tilde", "a=~/x", "'a=~/x'"},
		{"space", "a b", "'a b'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := shquote.Arg(tt.in); got != tt.want {
				t.Errorf("Arg(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestQuoteShell checks the quoting against the local /bin/sh.
func TestQuoteShell(t *testing.T) {
	t.Parallel()
	words := []string{"", "plain", "a b", "it's", "$(id)", "`id`", "\\", "a\nb\n", "\xff\xfe", "-e", "*", "~", "!x", "a=~", "x=1", "@:%+,"}
	for _, w := range words {
		got := printShell(t, w)
		if got != w {
			t.Errorf("sh read %q back as %q", w, got)
		}
	}
}

// printShell has /bin/sh print Arg(s) and returns what it printed.
func printShell(tb testing.TB, s string) string {
	tb.Helper()
	script := "printf %s " + shquote.Arg(s)
	cmd := exec.CommandContext(tb.Context(), "/bin/sh", "-c", script)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			tb.Fatalf("sh failed for %q: %v: %s", s, err, ee.Stderr)
		}
		tb.Fatalf("sh failed for %q: %v", s, err)
	}
	return string(out)
}

// unquote parses the subset of POSIX shell syntax that Quote produces:
// unquoted safe characters, single-quoted strings and \'.
func unquote(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch c := s[i]; c {
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return "", false
			}
			b.WriteString(s[i+1 : i+1+end])
			i += end + 2
		case '\\':
			if i+1 >= len(s) || s[i+1] != '\'' {
				return "", false
			}
			b.WriteByte('\'')
			i += 2
		default:
			if strings.IndexByte(" \t\n$`\"*?[]{}()<>|&;!~#", c) >= 0 {
				return "", false
			}
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), true
}
