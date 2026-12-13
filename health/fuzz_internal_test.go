package health

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// FuzzSummarize feeds untrusted response bodies to the probe's summary:
// it must be one short line of printable runes.
func FuzzSummarize(f *testing.F) {
	for _, s := range []string{
		"", `{"status":"stopping"}`, "{\"status\":\"\x1b[31mred\"}", "plain text\r\nsecond line",
		"\xff\xfe", strings.Repeat("x", 500), `{"status":""}`, `{"status":"   "}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		s := summarize(body)
		if !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxSummary+len("status ...") {
			t.Fatalf("summary %q too long or invalid", s)
		}
		if strings.TrimSpace(s) != s || strings.Contains(s, "  ") {
			t.Fatalf("summary %q has stray spaces", s)
		}
		for _, r := range s {
			if !unicode.IsPrint(r) {
				t.Fatalf("summary %q has unprintable %U", s, r)
			}
		}
	})
}

// FuzzValidName checks the name rules against a direct statement of them.
func FuzzValidName(f *testing.F) {
	for _, s := range []string{"db", "disk.data", "a-b_c.d1", "", ".", "a..b", "A", "1a", "a.", "é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		want := s != "" && len(s) <= MaxNameLen && s[0] >= 'a' && s[0] <= 'z'
		for seg := range strings.SplitSeq(s, ".") {
			want = want && seg != "" && strings.Trim(seg, "abcdefghijklmnopqrstuvwxyz0123456789_-") == ""
		}
		if got := validName(s); got != want {
			t.Fatalf("validName(%q) = %v, want %v", s, got, want)
		}
	})
}
