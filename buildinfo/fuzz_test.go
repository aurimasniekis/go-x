package buildinfo_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/buildinfo"
)

// isToken reports whether s is a non-empty RFC 9110 token.
func isToken(s string) bool {
	if s == "" {
		return false
	}

	for i := range len(s) {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
		if !ok {
			return false
		}
	}

	return true
}

func FuzzUserAgent(f *testing.F) {
	f.Add("tool", "v1.2.3")
	f.Add("", "")
	f.Add("my tool", "v1/2 (beta)")
	f.Add("tööl", "\xff\xfe")
	f.Add("a\r\nb", "1.0\t")

	f.Fuzz(func(t *testing.T, name, version string) {
		ua := buildinfo.Info{Name: name, Version: version}.UserAgent()

		product, ver, hasVersion := strings.Cut(ua, "/")
		if !isToken(product) {
			t.Fatalf("UserAgent() = %q: product %q is not a token", ua, product)
		}

		if hasVersion != (version != "") {
			t.Fatalf("UserAgent() = %q: version present = %v, want %v", ua, hasVersion, version != "")
		}

		if hasVersion && !isToken(ver) {
			t.Fatalf("UserAgent() = %q: version %q is not a token", ua, ver)
		}

		if isToken(name) && product != name {
			t.Fatalf("UserAgent() = %q changed the valid name %q", ua, name)
		}

		if isToken(version) && ver != version {
			t.Fatalf("UserAgent() = %q changed the valid version %q", ua, version)
		}
	})
}

func FuzzInfoString(f *testing.F) {
	f.Add("tool", "v1.2.3", "0123456789abcdef0123456789abcdef01234567", "2026-01-02T03:04:05Z")
	f.Add("", "", "", "")
	f.Add("x", "", "abc", "")

	f.Fuzz(func(t *testing.T, name, version, commit, date string) {
		info := buildinfo.Info{Name: name, Version: version, Commit: commit, Date: date}
		s := info.String()

		if !strings.HasPrefix(s, name) {
			t.Fatalf("String() = %q does not start with the name %q", s, name)
		}

		if version != "" && !strings.Contains(s, version) {
			t.Fatalf("String() = %q is missing the version %q", s, version)
		}

		if commit != "" {
			short := commit
			if len(short) > 12 {
				short = short[:12]
			}

			if !strings.Contains(s, "commit "+short) {
				t.Fatalf("String() = %q is missing commit %q", s, short)
			}
		}
	})
}
