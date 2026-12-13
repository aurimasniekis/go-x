package netpolicy_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// suffixList is a tiny public suffix list for tests: a few multi-label
// suffixes, otherwise the last label.
type suffixList struct{}

func (suffixList) PublicSuffix(domain string) string {
	for _, s := range []string{"co.uk", "github.io"} {
		if domain == s || strings.HasSuffix(domain, "."+s) {
			return s
		}
	}
	if _, last, ok := strings.CutLast(domain, "."); ok {
		return last
	}
	return domain
}

func (suffixList) String() string { return "test list" }

func TestSameSite(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		a, b     string
		withList bool // result with suffixList
		noList   bool // result with nil
	}{
		{"same host", "https://idp.example.com/", "https://idp.example.com/keys", true, true},
		{"different port", "https://idp.example.com/", "https://idp.example.com:8443/", true, true},
		{"case and trailing dot", "https://IDP.Example.com./", "https://idp.example.com/", true, true},
		{"subdomain", "https://example.com/", "https://auth.example.com/", true, true},
		{"deep subdomain", "https://idp.example.com/", "https://keys.eu.idp.example.com/", true, true},
		{"siblings", "https://login.example.com/", "https://api.example.com/", true, false},
		{"different domain", "https://idp.example.com/", "https://idp.example.net/", false, false},
		{"suffix trick", "https://example.com/", "https://evilexample.com/", false, false},
		{"scheme differs", "https://idp.example.com/", "http://idp.example.com/", false, false},
		{"multi-label suffix siblings", "https://a.example.co.uk/", "https://b.example.co.uk/", true, false},
		{"multi-label suffix strangers", "https://alice.co.uk/", "https://bob.co.uk/", false, false},
		{"hosted pages", "https://alice.github.io/", "https://bob.github.io/", false, false},
		{"public suffix host", "https://co.uk/", "https://alice.co.uk/", false, true},
		{"top-level domain", "https://com/", "https://example.com/", false, false},
		{"ip equal", "https://192.0.2.1/", "https://192.0.2.1:8443/", true, true},
		{"ip different", "https://192.0.2.1/", "https://192.0.2.2/", false, false},
		{"ip and name", "https://192.0.2.1/", "https://example.com/", false, false},
		{"v6 equal", "https://[2001:db8::1]/", "https://[2001:db8::1]/", true, true},
		{"single label", "http://localhost:1/", "http://localhost:2/", true, true},
		{"empty host", "https:///", "https:///", false, false},
		{"unicode case fold", "https://mydomain.com/", "https://login.mydoma%C4%B0n.com/", false, false},
		{"kelvin sign", "https://kelvin.example/", "https://\u212aelvin.example/", false, false},
		{"non-ASCII host equal to itself", "https://bücher.example/", "https://bücher.example/", false, false},
		{"non-ASCII subdomain", "https://example.com/", "https://bü.example.com/", false, false},
		{"punycode host compares normally", "https://xn--bcher-kva.example/", "https://XN--BCHER-KVA.example/", true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, err := url.Parse(tc.a)
			if err != nil {
				t.Fatal(err)
			}
			b, err := url.Parse(tc.b)
			if err != nil {
				t.Fatal(err)
			}
			if got := netpolicy.SameSite(a, b, suffixList{}); got != tc.withList {
				t.Errorf("SameSite(%s, %s, list) = %v, want %v", a, b, got, tc.withList)
			}
			if got := netpolicy.SameSite(b, a, suffixList{}); got != tc.withList {
				t.Errorf("SameSite(%s, %s, list) = %v, want %v (symmetry)", b, a, got, tc.withList)
			}
			if got := netpolicy.SameSite(a, b, nil); got != tc.noList {
				t.Errorf("SameSite(%s, %s, nil) = %v, want %v", a, b, got, tc.noList)
			}
		})
	}
}

func TestSameSiteNil(t *testing.T) {
	t.Parallel()

	u := &url.URL{Scheme: "https", Host: "example.com"}
	if netpolicy.SameSite(nil, u, nil) || netpolicy.SameSite(u, nil, nil) {
		t.Fatal("SameSite with a nil URL = true")
	}
}

// oddList returns suffixes that do not fit the domain.
type oddList struct{ suffix string }

func (l oddList) PublicSuffix(string) string { return l.suffix }
func (oddList) String() string               { return "odd list" }

func TestSameSiteMisbehavingList(t *testing.T) {
	t.Parallel()

	a := &url.URL{Scheme: "https", Host: "a.example.com"}
	b := &url.URL{Scheme: "https", Host: "b.example.com"}
	for _, suffix := range []string{"", "org", "a.example.com", ".com"} {
		if netpolicy.SameSite(a, b, oddList{suffix}) {
			t.Errorf("SameSite with suffix %q = true", suffix)
		}
	}
}
