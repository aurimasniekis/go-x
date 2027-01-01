package credential_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	credential "github.com/aurimasniekis/go-x/credential/core"
)

// FuzzAttachDestination checks the host binding against what net/url makes of
// the request that would be sent.
func FuzzAttachDestination(f *testing.F) {
	for _, seed := range []string{
		"api.example.com", "API.example.com:443", "evil.net", "api.example.com@evil.net", "[::1]:80",
		"x.files.example.com", "api.example.com.", "ap\xc4\xb0.example.com", "api.example.com%2f.evil.net",
	} {
		f.Add(seed, "")
		f.Add("api.example.com", seed)
	}
	b, err := credential.New([]credential.Binding{binding(credential.Static(secret))})
	if err != nil {
		f.Fatal(err)
	}
	bound := func(host string) bool {
		host = strings.ToLower(host)
		label, rest, _ := strings.Cut(host, ".")
		return host == "api.example.com" || host == "192.0.2.7" || host == "2001:db8::1" ||
			label != "" && rest == "files.example.com"
	}
	f.Fuzz(func(t *testing.T, urlHost, hostField string) {
		req := &http.Request{
			Method: http.MethodGet, Host: hostField, Header: http.Header{},
			URL: &url.URL{Scheme: "https", Host: urlHost, Path: "/"},
		}
		if _, err := b.Attach(t.Context(), "acme", "api", req); err != nil {
			if req.Header.Get("Authorization") != "" {
				t.Fatal("refused, but the header is set")
			}
			return
		}
		again, err := url.Parse(req.URL.String())
		if err != nil || !bound(again.Hostname()) {
			t.Fatalf("attached for %q (%v)", req.URL.Host, err)
		}
		if hostField != "" && !bound((&url.URL{Host: hostField}).Hostname()) {
			t.Fatalf("attached with Host %q", hostField)
		}
	})
}

// FuzzHostPattern checks that no accepted pattern matches a host outside it.
func FuzzHostPattern(f *testing.F) {
	for _, seed := range []string{"example.com", "*.example.com", "*.com", "*.co.uk", "::1", "127.1", "a_b.c"} {
		f.Add(seed, "api.example.com")
	}
	f.Fuzz(func(t *testing.T, pattern, host string) {
		bd := binding(credential.Static(secret))
		bd.Hosts = []string{pattern}
		b, err := credential.New([]credential.Binding{bd})
		if err != nil {
			return
		}
		req := &http.Request{
			Method: http.MethodGet, Header: http.Header{},
			URL: &url.URL{Scheme: "https", Host: host},
		}
		if _, err := b.Attach(t.Context(), "acme", "api", req); err != nil {
			return
		}
		got := strings.ToLower(req.URL.Hostname())
		if base, wild := strings.CutPrefix(pattern, "*."); wild {
			label, rest, _ := strings.Cut(got, ".")
			if label == "" || rest != base || !strings.Contains(base, ".") {
				t.Fatalf("%q matched %q", pattern, got)
			}
		} else if got != pattern {
			t.Fatalf("%q matched %q", pattern, got)
		}
	})
}
