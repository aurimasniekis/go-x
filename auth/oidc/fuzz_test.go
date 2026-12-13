package oidc_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
)

func FuzzSanitizeReturnTo(f *testing.F) {
	for _, s := range []string{"", "/", "/a?b=c", "//x", "/\\x", "https://x", "/a\nb", "javascript:alert(1)", "/%2f/x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := oidc.SanitizeReturnTo(in)
		if out == "/" {
			return
		}
		if out != in || !strings.HasPrefix(out, "/") || strings.HasPrefix(out, "//") || strings.ContainsAny(out, "\\\n\r") {
			t.Fatalf("SanitizeReturnTo(%q) = %q", in, out)
		}
	})
}

func FuzzJITRules(f *testing.F) {
	f.Add("a@example.com", "staff")
	f.Add("@@", "")
	f.Fuzz(func(t *testing.T, email, group string) {
		r := oidc.JITRules{EmailDomains: []string{"example.com"}, Groups: []string{"staff"}}
		ok, reason := r.Allow(oidc.Claims{Email: email, EmailVerified: true, Groups: []string{group}})
		if ok != (reason == "") {
			t.Fatalf("ok=%v reason=%q", ok, reason)
		}
		if ok && (!strings.HasSuffix(asciiLower(email), "@example.com") || group != "staff") {
			t.Fatalf("allowed %q %q", email, group)
		}
	})
}

// FuzzCallback feeds arbitrary callback parameters to a client with a flow
// pending. It must never panic and never accept them.
func FuzzCallback(f *testing.F) {
	idp := oidctest.New(f)
	c := oidc.NewClient(oidc.NewMemoryStore(), oidc.WithRedirectURI(callbackURI), oidc.WithNetPolicy(idp.NetPolicy()))
	p := idp.Provider("idp-1")
	f.Add("state", "code", "binding", "iss", "err")
	f.Fuzz(func(t *testing.T, state, code, binding, iss, errCode string) {
		if _, err := c.Callback(t.Context(), p, oidc.CallbackInput{State: state, Code: code, Binding: binding, Issuer: iss, Error: errCode}); err == nil {
			t.Fatal("Callback accepted forged input")
		}
	})
}

// FuzzIDToken feeds arbitrary ID tokens to a flow with a valid state and
// code. No malformed token may be accepted.
func FuzzIDToken(f *testing.F) {
	idp := oidctest.New(f)
	valid := idp.Mint(map[string]any{"sub": "x"})
	c := oidc.NewClient(oidc.NewMemoryStore(), oidc.WithRedirectURI(callbackURI), oidc.WithNetPolicy(idp.NetPolicy()))
	p := idp.Provider("idp-1")
	f.Add(valid)
	f.Add(valid + "x")
	f.Add("a.b.c")
	f.Add(`{"payload":"e30","signatures":[]}`)
	f.Fuzz(func(t *testing.T, tok string) {
		idp.TamperToken(func(string) string { return tok })
		start, err := c.Start(t.Context(), p, oidc.StartInput{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Callback(t.Context(), p, idp.Follow(t.Context(), start)); err == nil {
			t.Fatalf("accepted token %q", tok)
		}
	})
}

// asciiLower lower-cases ASCII letters only, so the oracle does not share
// the Unicode folding the implementation must not use.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
