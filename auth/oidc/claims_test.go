package oidc_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
)

func TestJITRulesAllow(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		rules  oidc.JITRules
		claims oidc.Claims
		ok     bool
		reason string
	}{
		{"zero rules allow all", oidc.JITRules{}, oidc.Claims{}, true, ""},
		{"domain match", oidc.JITRules{EmailDomains: []string{"Example.com"}}, oidc.Claims{Email: "a@example.COM"}, true, ""},
		{"domain with at sign", oidc.JITRules{EmailDomains: []string{"@example.com"}}, oidc.Claims{Email: "a@example.com"}, true, ""},
		{"domain mismatch", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{Email: "a@evil.com"}, false, "email_domain"},
		{"subdomain is not the domain", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{Email: "a@x.example.com"}, false, "email_domain"},
		{"suffix trick", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{Email: "a@example.com@evil.com"}, false, "email_missing"},
		{"no email", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{}, false, "email_missing"},
		{"empty local part", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{Email: "@example.com"}, false, "email_missing"},
		{"space in address", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{Email: "a b@example.com"}, false, "email_missing"},
		{"unverified", oidc.JITRules{RequireVerifiedEmail: true}, oidc.Claims{Email: "a@example.com"}, false, "email_unverified"},
		{"verified", oidc.JITRules{RequireVerifiedEmail: true}, oidc.Claims{EmailVerified: true}, true, ""},
		{"group match", oidc.JITRules{Groups: []string{"staff"}}, oidc.Claims{Groups: []string{"x", "staff"}}, true, ""},
		{"group is case sensitive", oidc.JITRules{Groups: []string{"staff"}}, oidc.Claims{Groups: []string{"Staff"}}, false, "group"},
		{"no groups", oidc.JITRules{Groups: []string{"staff"}}, oidc.Claims{}, false, "group"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ok, reason := tt.rules.Allow(tt.claims)
			if ok != tt.ok || reason != tt.reason {
				t.Errorf("Allow = %v, %q; want %v, %q", ok, reason, tt.ok, tt.reason)
			}
		})
	}
}

func TestSanitizeReturnTo(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"", "/"},
		{"/", "/"},
		{"/home", "/home"},
		{"/home?tab=1&x=/y#frag", "/home?tab=1&x=/y#frag"},
		{"//evil.example", "/"},
		{"/\\evil.example", "/"},
		{"/a\\b", "/"},
		{"https://evil.example", "/"},
		{"home", "/"},
		{"/ok\nSet-Cookie: x", "/"},
		{"/ok\x7f", "/"},
		{"/redirect?u=https://x.example", "/redirect?u=https://x.example"},
		{"/%2e%2e/x", "/%2e%2e/x"},
		{"/" + string(make([]byte, 3000)), "/"},
	}
	for _, tt := range tests {
		if got := oidc.SanitizeReturnTo(tt.in); got != tt.want {
			t.Errorf("SanitizeReturnTo(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestMemoryStoreSweepsExpired(t *testing.T) {
	t.Parallel()
	s := oidc.NewMemoryStore()
	old := oidc.FlowState{StateDigest: []byte("old"), StartedAt: time0, ExpiresAt: time0.Add(1)}
	if err := s.Put(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(t.Context(), oidc.FlowState{StateDigest: []byte("new"), StartedAt: time0.Add(10), ExpiresAt: time0.Add(20)}); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 1 {
		t.Errorf("Len = %d, want 1 after sweeping the expired record", s.Len())
	}
	if err := s.Put(t.Context(), oidc.FlowState{}); err == nil {
		t.Error("Put with an empty digest succeeded")
	}
}
