package gitexec_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/gitexec"
)

func FuzzValidBranch(f *testing.F) {
	for _, s := range []string{"main", "feat/x-1", "a..b", "-x", "a.lock", "a/.b", "a//b", "", "a/", "x.", "é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !gitexec.ValidBranch(s) {
			return
		}
		if strings.HasPrefix(s, "-") || strings.Contains(s, "..") || strings.ContainsAny(s, " ~^:?*[\\@{}\x00") ||
			strings.HasSuffix(s, ".lock") || strings.HasSuffix(s, "/") || len(s) > 100 || s == "" {
			t.Errorf("ValidBranch(%q) accepted an unsafe name", s)
		}
	})
}

func FuzzValidRelPath(f *testing.F) {
	for _, s := range []string{"a", "a/b", "../x", "/abs", ".git/config", "a/./b", "-x", "a\\b", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !gitexec.ValidRelPath(s) {
			return
		}
		for seg := range strings.SplitSeq(s, "/") {
			if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") || strings.HasPrefix(seg, "-") {
				t.Errorf("ValidRelPath(%q) accepted segment %q", s, seg)
			}
		}
	})
}

func FuzzParseRemote(f *testing.F) {
	for _, s := range []string{
		"https://example.com/a/b.git", "git@github.com:o/r.git", "ssh://git@h:22/x", "ext::sh -c id", "-oProxyCommand=x",
		"https://u:p@h/x", "/abs/path", "file:///x", "ssh://-oFoo/x", "h:path", "https://h/x?token=1", "a b",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, opts := range [][]gitexec.RemoteOption{nil, {gitexec.AllowLocal()}} {
			r, err := gitexec.ParseRemote(s, opts...)
			if err != nil {
				if !strings.Contains(err.Error(), "invalid remote") || strings.Contains(err.Error(), s) && len(s) > 24 {
					t.Errorf("ParseRemote(%q) error %q is wrong or repeats the address", s, err)
				}
				continue
			}
			if strings.HasPrefix(s, "-") || strings.HasPrefix(r.Host, "-") || strings.HasPrefix(r.User, "-") ||
				strings.IndexFunc(s, func(c rune) bool { return c <= ' ' || c == 0x7f }) >= 0 {
				t.Errorf("ParseRemote(%q) accepted an unsafe address: %+v", s, r)
			}
			if r.Scheme != "" && r.Scheme != "file" && strings.Contains(r.String(), "@") && !r.SSH() {
				t.Errorf("String() of %q keeps user information: %q", s, r.String())
			}
		}
	})
}

func FuzzRedactURL(f *testing.F) {
	for _, s := range []string{"https://u:p@h/x?t=1#f", "ssh://git@h/x", "git@h:x", "", "://", "https://h"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := gitexec.RedactURL(s)
		if again := gitexec.RedactURL(out); again != out {
			t.Errorf("RedactURL is not idempotent: %q -> %q -> %q", s, out, again)
		}
	})
}
