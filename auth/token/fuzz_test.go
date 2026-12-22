package token_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
)

func FuzzCheck(f *testing.F) {
	format := token.MustFormat("acme", "at")
	f.Add("acme_at_" + strings.Repeat("A", 43))
	f.Add("acme_at_" + strings.Repeat("_", 42) + "w")
	f.Add("acme_at_" + strings.Repeat("_", 43))
	f.Add("acme_at_")
	f.Add("")
	f.Add("acme_rt_" + strings.Repeat("-", 43))
	f.Fuzz(func(t *testing.T, raw string) {
		err := format.Check(raw)
		if err != nil {
			if !errors.Is(err, token.ErrMalformed) {
				t.Fatalf("Check error %v does not wrap ErrMalformed", err)
			}
			return
		}
		body, ok := strings.CutPrefix(raw, format.Prefix())
		if !ok || len(raw) != format.Len() {
			t.Fatalf("Check accepted %q with a wrong prefix or length", raw)
		}
		b, derr := base64.RawURLEncoding.Strict().DecodeString(body)
		if derr != nil || len(b) != token.SecretLen {
			t.Fatalf("Check accepted %q, which does not decode to 32 bytes: %v", raw, derr)
		}
		if base64.RawURLEncoding.EncodeToString(b) != body {
			t.Fatalf("Check accepted a non-canonical encoding %q", raw)
		}
	})
}

// FuzzPublicIDCheck also checks that redacting an accepted token leaves no
// secret behind.
func FuzzPublicIDCheck(f *testing.F) {
	format := token.MustPublicIDFormat("acme", "")
	f.Add("acme_abcd2345_" + strings.Repeat("A", 43))
	f.Add("acme_abcd2345_" + strings.Repeat("-", 42) + "w")
	f.Add("acme_abcd2345-" + strings.Repeat("A", 43))
	f.Add("acme_")
	f.Fuzz(func(t *testing.T, raw string) {
		if err := format.Check(raw); err != nil {
			if !errors.Is(err, token.ErrMalformed) {
				t.Fatalf("Check error %v does not wrap ErrMalformed", err)
			}
			return
		}
		if len(raw) != format.Len() {
			t.Fatalf("Check accepted %q with a wrong length", raw)
		}
		head := raw[:format.Len()-token.EncodedSecretLen]
		if got := format.Redact(raw); got != head+"[REDACTED]" {
			t.Fatalf("Redact(%q) = %q", raw, got)
		}
	})
}

func FuzzParseCIDRs(f *testing.F) {
	for _, s := range []string{"10.0.0.0/16", "192.0.2.7", "2001:db8::/48", "::ffff:10.0.0.0/112", "10.0.0.1/8", "fe80::1%eth0", "", "x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ps, err := token.ParseCIDRs([]string{s}, token.DefaultMinPrefixV4, token.DefaultMinPrefixV6)
		if err != nil {
			if !errors.Is(err, token.ErrInvalidCIDR) {
				t.Fatalf("error %v does not wrap ErrInvalidCIDR", err)
			}
			return
		}
		for _, p := range ps {
			if !p.IsValid() || p.Masked() != p || p.Addr().Is4In6() || p.Addr().Zone() != "" {
				t.Fatalf("ParseCIDRs(%q) returned non-canonical %v", s, p)
			}
			if p.Addr().Is4() && p.Bits() < token.DefaultMinPrefixV4 || p.Addr().Is6() && p.Bits() < token.DefaultMinPrefixV6 {
				t.Fatalf("ParseCIDRs(%q) returned too broad %v", s, p)
			}
		}
	})
}
