package oidc_test

import (
	"errors"
	"testing"
	"time"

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
		{"kelvin sign is not k", oidc.JITRules{EmailDomains: []string{"kexample.com"}}, oidc.Claims{EmailVerified: true, Email: "eve@\u212Aexample.com"}, false, "email_domain"},
		{"long s is not s", oidc.JITRules{EmailDomains: []string{"sexample.com"}}, oidc.Claims{EmailVerified: true, Email: "eve@\u017Fexample.com"}, false, "email_domain"},
		{"non-ascii rule never matches", oidc.JITRules{EmailDomains: []string{"\u212Aexample.com"}}, oidc.Claims{EmailVerified: true, Email: "eve@\u212Aexample.com"}, false, "email_domain"},
		{"domains need a verified email", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{Email: "a@example.com"}, false, "email_unverified"},
		{"zero rules allow all", oidc.JITRules{}, oidc.Claims{}, true, ""},
		{"domain match", oidc.JITRules{EmailDomains: []string{"Example.com"}}, oidc.Claims{EmailVerified: true, Email: "a@example.COM"}, true, ""},
		{"domain with at sign", oidc.JITRules{EmailDomains: []string{"@example.com"}}, oidc.Claims{EmailVerified: true, Email: "a@example.com"}, true, ""},
		{"domain mismatch", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{EmailVerified: true, Email: "a@evil.com"}, false, "email_domain"},
		{"subdomain is not the domain", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{EmailVerified: true, Email: "a@x.example.com"}, false, "email_domain"},
		{"suffix trick", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{EmailVerified: true, Email: "a@example.com@evil.com"}, false, "email_missing"},
		{"no email", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{EmailVerified: true}, false, "email_missing"},
		{"empty local part", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{EmailVerified: true, Email: "@example.com"}, false, "email_missing"},
		{"space in address", oidc.JITRules{EmailDomains: []string{"example.com"}}, oidc.Claims{EmailVerified: true, Email: "a b@example.com"}, false, "email_missing"},
		{"unverified", oidc.JITRules{RequireVerifiedEmail: true}, oidc.Claims{Email: "a@example.com"}, false, "email_unverified"},
		{"verified", oidc.JITRules{RequireVerifiedEmail: true}, oidc.Claims{EmailVerified: true}, true, ""},
		{"group match", oidc.JITRules{Groups: []string{"staff"}}, oidc.Claims{Groups: []string{"x", "staff"}}, true, ""},
		{"group is case sensitive", oidc.JITRules{Groups: []string{"staff"}}, oidc.Claims{Groups: []string{"Staff"}}, false, "group"},
		{"tenant match", oidc.JITRules{Tenants: []string{"T-1"}}, oidc.Claims{Tenant: "t-1"}, true, ""},
		{"tenant mismatch", oidc.JITRules{Tenants: []string{"t-1"}}, oidc.Claims{Tenant: "t-2"}, false, "tenant"},
		{"tenant missing", oidc.JITRules{Tenants: []string{"t-1"}}, oidc.Claims{}, false, "tenant"},
		{"hosted domain match", oidc.JITRules{HostedDomains: []string{"Example.com"}}, oidc.Claims{HostedDomain: "example.com"}, true, ""},
		{"hosted domain mismatch", oidc.JITRules{HostedDomains: []string{"example.com"}}, oidc.Claims{HostedDomain: "evil.com"}, false, "hosted_domain"},
		{"hosted domain missing", oidc.JITRules{HostedDomains: []string{"example.com"}}, oidc.Claims{}, false, "hosted_domain"},
		{"hosted domain needs no verified email", oidc.JITRules{HostedDomains: []string{"example.com"}}, oidc.Claims{HostedDomain: "example.com"}, true, ""},
		{"tenant before group", oidc.JITRules{Tenants: []string{"t-1"}, Groups: []string{"g"}}, oidc.Claims{Tenant: "t-2"}, false, "tenant"},
		{"tenant ok, group fails", oidc.JITRules{Tenants: []string{"t-1"}, Groups: []string{"g"}}, oidc.Claims{Tenant: "t-1"}, false, "group"},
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
	if err := s.Put(t.Context(), oidc.FlowState{StateDigest: []byte("new"), StartedAt: time0.Add(2 * time.Minute), ExpiresAt: time0.Add(3 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 1 {
		t.Errorf("Len = %d, want 1 after sweeping the expired record", s.Len())
	}
	if err := s.Put(t.Context(), oidc.FlowState{}); err == nil {
		t.Error("Put with an empty digest succeeded")
	}
}

func TestMemoryStorePurge(t *testing.T) {
	t.Parallel()
	s := oidc.NewMemoryStore(oidc.WithMemoryStoreLimit(2))
	put := func(d string, ttl time.Duration) {
		t.Helper()
		if err := s.Put(t.Context(), oidc.FlowState{StateDigest: []byte(d), StartedAt: time0, ExpiresAt: time0.Add(ttl)}); err != nil {
			t.Fatal(err)
		}
	}
	put("a", time.Minute)
	put("b", time.Hour)
	if err := s.Put(t.Context(), oidc.FlowState{StateDigest: []byte("c"), StartedAt: time0, ExpiresAt: time0.Add(time.Hour)}); !errors.Is(err, oidc.ErrStoreFull) {
		t.Fatalf("Put on a full store = %v, want ErrStoreFull", err)
	}
	if n := s.Purge(time0.Add(30 * time.Second)); n != 0 {
		t.Errorf("Purge before expiry = %d, want 0", n)
	}
	if n := s.Purge(time0.Add(2 * time.Minute)); n != 1 {
		t.Errorf("Purge = %d, want 1", n)
	}
	if s.Len() != 1 {
		t.Errorf("Len = %d, want 1", s.Len())
	}
	put("c", time.Hour) // the freed slot is usable at once, with no sweep wait
}

func TestMemoryStoreSweepsRarelyAndIsBounded(t *testing.T) {
	t.Parallel()
	s := oidc.NewMemoryStore(oidc.WithMemoryStoreLimit(2))
	put := func(d string, at time.Duration, ttl time.Duration) error {
		return s.Put(t.Context(), oidc.FlowState{StateDigest: []byte(d), StartedAt: time0.Add(at), ExpiresAt: time0.Add(at + ttl)})
	}
	if err := put("a", 0, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := put("b", time.Hour, time.Minute); err != nil { // sweeps a
		t.Fatal(err)
	}
	if err := put("c", time.Hour+time.Second, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := put("d", time.Hour+2*time.Second, time.Minute); !errors.Is(err, oidc.ErrStoreFull) {
		t.Fatalf("Put on a full store = %v, want ErrStoreFull", err)
	}
	if err := put("d", time.Hour+3*time.Minute, time.Minute); err != nil { // b and c expired
		t.Fatalf("Put after expiry = %v", err)
	}
	if s.Len() != 1 {
		t.Errorf("Len = %d, want 1", s.Len())
	}
}

func TestClaimsExtra(t *testing.T) {
	t.Parallel()
	c := oidc.Claims{Raw: []byte(`{"n":3,"s":"x"}`)}
	var n int
	var s string
	if err := c.Extra("n", &n); err != nil || n != 3 {
		t.Errorf("Extra(n) = %d, %v", n, err)
	}
	if err := c.Extra("s", &s); err != nil || s != "x" {
		t.Errorf("Extra(s) = %q, %v", s, err)
	}
	if err := c.Extra("s", &n); err == nil || errors.Is(err, oidc.ErrClaimNotFound) {
		t.Errorf("Extra(s into int) = %v, want a decoding error", err)
	}
	if err := c.Extra("missing", &s); !errors.Is(err, oidc.ErrClaimNotFound) {
		t.Errorf("Extra(missing) = %v", err)
	}
	if err := (oidc.Claims{}).Extra("n", &n); !errors.Is(err, oidc.ErrClaimNotFound) {
		t.Errorf("Extra on empty Claims = %v", err)
	}
	if err := (oidc.Claims{Raw: []byte("[")}).Extra("n", &n); err == nil || errors.Is(err, oidc.ErrClaimNotFound) {
		t.Errorf("Extra on broken raw = %v", err)
	}
}
