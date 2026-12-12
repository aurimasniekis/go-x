package session_test

import (
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

// redirectVector is one case of testdata/safe-redirect-vectors.json. A
// target that is ok comes back unchanged; others come back as "/".
type redirectVector struct {
	Name  string   `json:"name"`
	Input string   `json:"input"`
	Deny  []string `json:"deny"`
	OK    bool     `json:"ok"`
}

func TestSafeRedirectVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/safe-redirect-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []redirectVector
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) < 30 {
		t.Fatalf("only %d vectors", len(vectors))
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			t.Parallel()
			got, ok := session.SafeRedirect(v.Input, v.Deny...)
			want := "/"
			if v.OK {
				want = v.Input
			}
			if ok != v.OK || got != want {
				t.Errorf("SafeRedirect(%q, %q) = %q, %v; want %q, %v", v.Input, v.Deny, got, ok, want, v.OK)
			}
		})
	}
}

func TestSafeRedirectLength(t *testing.T) {
	t.Parallel()
	limit := "/" + strings.Repeat("a", session.MaxRedirectLen-1)
	if _, ok := session.SafeRedirect(limit); !ok {
		t.Error("target of MaxRedirectLen refused")
	}
	if _, ok := session.SafeRedirect(limit + "a"); ok {
		t.Error("target longer than MaxRedirectLen accepted")
	}
}

// checkRedirect fails if an accepted target could leave the site.
func checkRedirect(t *testing.T, in, got string, ok bool) {
	t.Helper()
	if !ok {
		if got != "/" {
			t.Fatalf("SafeRedirect(%q) refused with %q, want \"/\"", in, got)
		}
		return
	}
	if got != in {
		t.Fatalf("SafeRedirect(%q) = %q: accepted targets must come back unchanged", in, got)
	}
	base, _ := url.Parse("https://app.example.com/start/page")
	ref, err := url.Parse(got)
	if err != nil {
		t.Fatalf("accepted %q does not parse: %v", got, err)
	}
	res := base.ResolveReference(ref)
	if res.Host != "app.example.com" || res.Scheme != "https" || res.User != nil {
		t.Fatalf("accepted %q resolves to %q", got, res)
	}
	if strings.HasPrefix(res.Path, "//") || strings.ContainsAny(got, "\\\r\n\t ") {
		t.Fatalf("accepted %q has a dangerous path %q", got, res.Path)
	}
	for seg := range strings.SplitSeq(res.Path, "/") {
		if seg == ".." || seg == "." {
			t.Fatalf("accepted %q has dot segments", got)
		}
	}
}
