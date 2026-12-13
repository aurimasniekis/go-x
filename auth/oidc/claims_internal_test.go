package oidc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func decode(tb testing.TB, s string) map[string]any {
	tb.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		tb.Fatal(err)
	}
	return m
}

func TestGroupsClaimPaths(t *testing.T) {
	t.Parallel()
	const doc = `{
		"groups": ["g1", "g2", 7, ""],
		"single": "only",
		"realm_access": {"roles": ["r1"]},
		"https://example.com/groups": ["u1"],
		"https://example.com": {"a.b": {"c": ["deep"]}},
		"flat.name": ["flat"],
		"num": 3
	}`
	m := decode(t, doc)
	tests := []struct {
		path string
		want []string
	}{
		{"groups", []string{"g1", "g2"}},
		{"single", []string{"only"}},
		{"realm_access.roles", []string{"r1"}},
		{"https://example.com/groups", []string{"u1"}},
		{"https://example.com.a.b.c", []string{"deep"}},
		{"flat.name", []string{"flat"}},
		{"num", nil},
		{"missing", nil},
		{"realm_access.missing", nil},
		{"", nil},
		{"..", nil},
	}
	for _, tt := range tests {
		got := stringList(lookupPath(m, tt.path))
		if !slices.Equal(got, tt.want) {
			t.Errorf("path %q = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestStringListCaps(t *testing.T) {
	t.Parallel()
	var in []any
	for range 600 {
		in = append(in, "g")
	}
	in = append(in, strings.Repeat("x", maxGroupBytes+1))
	if got := stringList(in); len(got) != maxGroups {
		t.Errorf("len = %d, want %d", len(got), maxGroups)
	}
}

func TestClaimsFromTypes(t *testing.T) {
	t.Parallel()
	m := decode(t, `{"iss":"i","sub":"s","email":" a@b.c ","email_verified":"true","auth_time":1700000000.5,"amr":["pwd","otp"],"acr":"x","name":"N","preferred_username":"u"}`)
	c := claimsFrom(m, "")
	if c.Email != "a@b.c" || !c.EmailVerified || c.AuthTime.Unix() != 1700000000 || len(c.AMR) != 2 ||
		c.ACR != "x" || c.Name != "N" || c.PreferredUsername != "u" || c.Issuer != "i" || c.Subject != "s" {
		t.Errorf("claims = %+v", c)
	}
	for _, bad := range []string{`{"auth_time":-5}`, `{"auth_time":"x"}`, `{"auth_time":1e30}`, `{"email_verified":1}`} {
		c := claimsFrom(decode(t, bad), "")
		if !c.AuthTime.IsZero() || c.EmailVerified {
			t.Errorf("claims for %s = %+v", bad, c)
		}
	}
}

func TestClampedOptions(t *testing.T) {
	t.Parallel()
	c := NewClient(NewMemoryStore(), WithStateTTL(-1), WithSkew(-1), WithJWKSMinRefetch(0), WithDiscoveryTTL(0),
		WithSigningAlgs("HS256", "none"), WithClock(nil), WithRandom(nil), WithSkew(time0Hour*5))
	if c.cfg.stateTTL != DefaultStateTTL || c.cfg.skew != MaxSkew || c.cfg.minRefetch != DefaultJWKSMinRefetch ||
		c.cfg.discoveryTTL != DefaultDiscoveryTTL || len(c.cfg.algs) != 3 || c.cfg.now == nil || c.cfg.rand == nil {
		t.Errorf("config = %+v", c.cfg)
	}
}

const time0Hour = 3600 * 1e9
