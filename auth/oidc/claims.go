package oidc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	maxGroups     = 512
	maxGroupBytes = 256
)

// Claims are the identity claims of a verified ID token.
type Claims struct {
	// Issuer is the iss claim.
	Issuer string
	// Subject is the sub claim: the user's stable identifier at the provider.
	// Link identities by (Issuer, Subject), never by e-mail.
	Subject string
	// Email is the email claim; empty when absent.
	Email string
	// EmailVerified is the email_verified claim; false when absent. A string
	// "true" counts as true, as some providers send it.
	EmailVerified bool
	// Name is the name claim.
	Name string
	// PreferredUsername is the preferred_username claim.
	PreferredUsername string
	// Groups are the values of the provider's groups claim, see
	// [Provider.GroupsClaim]; at most 512 entries of at most 256 bytes.
	Groups []string
	// AuthTime is the auth_time claim: when the user last authenticated at
	// the provider; zero when absent.
	AuthTime time.Time
	// ACR is the acr claim.
	ACR string
	// AMR is the amr claim.
	AMR []string
	// Tenant is the tid claim: the Microsoft Entra tenant the user signed in
	// through; empty when absent. Pin it with [JITRules.Tenants].
	Tenant string
	// HostedDomain is the hd claim: the Google Workspace domain of the
	// account; empty when absent (consumer accounts have none). Pin it with
	// [JITRules.HostedDomains].
	HostedDomain string
	// Raw holds every claim of the verified ID token as a JSON object, for
	// claims this package does not model. Read single claims with
	// [Claims.Extra]. It is nil on a Claims you build yourself.
	Raw json.RawMessage
}

// ErrClaimNotFound is returned by [Claims.Extra] when the ID token has no
// such claim, or when the Claims carry no raw token claims.
var ErrClaimNotFound = errors.New("oidc: claim not found")

// Extra decodes the named top-level claim of the ID token into v, which must
// be a non-nil pointer, as [json.Unmarshal] does. It returns
// [ErrClaimNotFound] when the claim is absent, and a wrapped decoding error
// when the claim does not fit v. It is safe for concurrent use.
func (c Claims) Extra(name string, v any) error {
	if len(c.Raw) == 0 {
		return fmt.Errorf("%w: %s", ErrClaimNotFound, name)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(c.Raw, &m); err != nil {
		return fmt.Errorf("oidc: raw claims: %w", err)
	}
	raw, ok := m[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrClaimNotFound, name)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("oidc: claim %s: %w", name, err)
	}
	return nil
}

// JITRules decides whether a user the provider vouches for may be created
// on first sign-in (just-in-time provisioning). The zero value allows
// everyone; each field narrows it. Creating the user stays in your
// application. A JITRules is a plain value, safe to share.
type JITRules struct {
	// EmailDomains lists the allowed e-mail domains, compared against the
	// part after the "@" with ASCII-only case folding: a domain with any
	// non-ASCII byte (on either side) never matches, so Unicode look-alikes
	// such as U+212A KELVIN SIGN cannot stand in for "k"; write IDN domains
	// in their ASCII (punycode) form. Setting it implies a verified e-mail:
	// an unverified address is rejected with "email_unverified", because
	// a domain allowlist on an address the user may have typed themselves
	// restricts nothing. Empty allows any (or no) e-mail.
	EmailDomains []string
	// Groups lists groups of which the user must have at least one, compared
	// exactly. Empty allows any groups.
	Groups []string
	// Tenants lists the allowed Microsoft Entra tenant IDs (the tid claim),
	// compared with ASCII-only case folding. A token without tid is
	// rejected. Use it with a multi-tenant Entra provider ("common" or
	// "organizations" issuer), where the issuer alone does not pin your
	// tenant. Empty allows any.
	Tenants []string
	// HostedDomains lists the allowed Google Workspace domains (the hd
	// claim), compared with ASCII-only case folding. A token without hd
	// (a consumer account) is rejected. Unlike an e-mail domain it does not
	// need a verified e-mail. Empty allows any.
	HostedDomains []string
	// RequireVerifiedEmail requires email_verified to be true.
	RequireVerifiedEmail bool
}

// Allow reports whether c satisfies the rules. When it does not, the
// string is a short reason code: "email_unverified", "email_missing",
// "email_domain", "tenant", "hosted_domain" or "group". Rules are checked in
// that order. The reason is
// for logs and audit; show users a generic message.
func (r JITRules) Allow(c Claims) (bool, string) {
	if (r.RequireVerifiedEmail || len(r.EmailDomains) > 0) && !c.EmailVerified {
		return false, "email_unverified"
	}
	if len(r.EmailDomains) > 0 {
		dom, ok := emailDomain(c.Email)
		if !ok {
			return false, "email_missing"
		}
		found := false
		for _, d := range r.EmailDomains {
			if asciiEqualFold(strings.TrimPrefix(d, "@"), dom) {
				found = true
				break
			}
		}
		if !found {
			return false, "email_domain"
		}
	}
	if len(r.Tenants) > 0 && !containsFold(r.Tenants, c.Tenant) {
		return false, "tenant"
	}
	if len(r.HostedDomains) > 0 && !containsFold(r.HostedDomains, c.HostedDomain) {
		return false, "hosted_domain"
	}
	if len(r.Groups) > 0 {
		for _, g := range c.Groups {
			if slices.Contains(r.Groups, g) {
				return true, ""
			}
		}
		return false, "group"
	}
	return true, ""
}

// containsFold reports whether list holds a non-empty entry equal to v under
// [asciiEqualFold].
func containsFold(list []string, v string) bool {
	return v != "" && slices.ContainsFunc(list, func(s string) bool { return asciiEqualFold(s, v) })
}

// asciiEqualFold reports whether a and b are equal when only ASCII letters
// are folded. Strings with a non-ASCII byte never match, unlike
// strings.EqualFold, which uses Unicode folding.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if x >= 0x80 || y >= 0x80 {
			return false
		}
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// emailDomain returns the domain of addr when addr has exactly one "@"
// with a non-empty local part and domain and no spaces.
func emailDomain(addr string) (string, bool) {
	if strings.ContainsAny(addr, " \t\r\n") || strings.Count(addr, "@") != 1 {
		return "", false
	}
	local, dom, _ := strings.Cut(addr, "@")
	if local == "" || dom == "" {
		return "", false
	}
	return dom, true
}

// claimsFrom extracts [Claims] from decoded token claims.
func claimsFrom(m map[string]any, groupsClaim string) Claims {
	c := Claims{
		Issuer:            strClaim(m, "iss"),
		Subject:           strClaim(m, "sub"),
		Email:             strings.TrimSpace(strClaim(m, "email")),
		EmailVerified:     boolClaim(m["email_verified"]),
		Name:              strClaim(m, "name"),
		PreferredUsername: strClaim(m, "preferred_username"),
		ACR:               strClaim(m, "acr"),
		AMR:               stringList(m["amr"]),
		Groups:            stringList(lookupPath(m, groupsClaim)),
		Tenant:            strClaim(m, "tid"),
		HostedDomain:      strClaim(m, "hd"),
	}
	if raw, err := json.Marshal(m); err == nil {
		c.Raw = raw
	}
	if t, ok := timeClaim(m, "auth_time"); ok {
		c.AuthTime = t
	}
	return c
}

// lookupPath finds path in m. A key equal to the whole path wins; otherwise
// the path is split at dots, trying the longest object key first, so both
// "realm_access.roles" and a URL key such as "https://example.com/groups"
// resolve.
func lookupPath(m map[string]any, path string) any {
	if path == "" {
		return nil
	}
	if v, ok := m[path]; ok {
		return v
	}
	for i := len(path) - 1; i > 0; i-- {
		if path[i] != '.' {
			continue
		}
		sub, ok := m[path[:i]].(map[string]any)
		if !ok {
			continue
		}
		if v := lookupPath(sub, path[i+1:]); v != nil {
			return v
		}
	}
	return nil
}

// stringList reads a JSON array of strings, or a single string; other
// values are skipped. The result is capped.
func stringList(v any) []string {
	var out []string
	add := func(s string) {
		if s != "" && len(s) <= maxGroupBytes && len(out) < maxGroups {
			out = append(out, s)
		}
	}
	switch x := v.(type) {
	case string:
		add(x)
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				add(s)
			}
		}
	}
	return out
}

func strClaim(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func boolClaim(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true"
	}
	return false
}

// timeClaim reads a NumericDate (seconds, possibly fractional).
func timeClaim(m map[string]any, k string) (time.Time, bool) {
	n, ok := m[k].(json.Number)
	if !ok {
		return time.Time{}, false
	}
	f, err := n.Float64()
	if err != nil || f < 0 || f > 1<<40 {
		return time.Time{}, false
	}
	sec := int64(f)
	return time.Unix(sec, int64((f-float64(sec))*1e9)).UTC(), true
}
