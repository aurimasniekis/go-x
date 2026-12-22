package netpolicy_test

import (
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
)

func FuzzCheckURL(f *testing.F) {
	for _, s := range []string{
		"https://idp.example.com/.well-known/openid-configuration",
		"http://localhost:8080/",
		"https://127.0.0.1/",
		"https://[::ffff:169.254.169.254]/",
		"https://[fe80::1%25eth0]:443/",
		"https://user:pw@idp.example.com/",
		"https:opaque",
		"https://idp.example.com:65536/",
		"//idp.example.com",
		"file:///etc/passwd",
		"https://0x7f.1/",
		"https://2130706433/",
	} {
		f.Add(s)
	}
	strict := netpolicy.Policy{}
	dev := netpolicy.Policy{AllowPrivate: true, AllowHTTP: func(h string) bool { return h == "localhost" }}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		_ = dev.CheckURL(u)
		if err := strict.CheckURL(u); err != nil {
			return
		}
		// Whatever the zero policy accepts is https, has a host, carries
		// no credentials, and is not a blocked IP literal.
		if !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
			t.Fatalf("CheckURL accepted %q", raw)
		}
		if addr, err := netip.ParseAddr(u.Hostname()); err == nil {
			if strict.CheckAddr(addr) != nil {
				t.Fatalf("CheckURL accepted blocked literal %q", raw)
			}
		}
		if !dev.AllowPrivate || dev.CheckURL(u) != nil {
			t.Fatalf("dev policy refused %q, which the zero policy accepts", raw)
		}
	})
}

func FuzzCheckAddr(f *testing.F) {
	for _, s := range []string{"127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::a9fe:a9fe", "2002:a00:1::1", "2001::5601:5601", "2606:4700::1111", "fe80::1"} {
		a := netip.MustParseAddr(s).As16()
		f.Add(a[:])
	}
	strict := netpolicy.Policy{}
	relaxed := netpolicy.Policy{AllowPrivate: true}
	scoped := netpolicy.Policy{PrivatePrefixes: []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0"),
	}}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) != 16 {
			return
		}
		a := netip.AddrFrom16([16]byte(b))
		s, r := strict.CheckAddr(a), relaxed.CheckAddr(a)
		if s == nil && r != nil {
			t.Fatalf("%s allowed by the zero policy but not with AllowPrivate", a)
		}
		if (scoped.CheckAddr(a) == nil) != (r == nil) {
			t.Fatalf("%s: PrivatePrefixes of everything and AllowPrivate disagree", a)
		}
		if a.Is4In6() && (s == nil) != (strict.CheckAddr(a.Unmap()) == nil) {
			t.Fatalf("%s and its IPv4 form disagree", a)
		}
		if (s == nil) != (strict.CheckAddr(a.WithZone("z")) == nil) {
			t.Fatalf("%s: zone changes the result", a)
		}
	})
}

func FuzzSameSite(f *testing.F) {
	f.Add("https://idp.example.com/", "https://keys.idp.example.com/")
	f.Add("https://a.example.co.uk/", "https://b.example.co.uk/")
	f.Add("https://192.0.2.1/", "https://[2001:db8::1]/")
	f.Add("//.", "0")
	f.Fuzz(func(t *testing.T, ra, rb string) {
		a, err := url.Parse(ra)
		if err != nil {
			return
		}
		b, err := url.Parse(rb)
		if err != nil {
			return
		}
		for _, psl := range []suffixList{{}} {
			if netpolicy.SameSite(a, b, psl) != netpolicy.SameSite(b, a, psl) {
				t.Fatalf("SameSite(%q, %q) is not symmetric", ra, rb)
			}
		}
		if netpolicy.SameSite(a, b, nil) != netpolicy.SameSite(b, a, nil) {
			t.Fatalf("SameSite(%q, %q, nil) is not symmetric", ra, rb)
		}
		if strings.TrimSuffix(a.Hostname(), ".") != "" && (!netpolicy.SameSite(a, a, nil) || !netpolicy.SameSite(a, a, suffixList{})) {
			t.Fatalf("SameSite(%q, itself) = false", ra)
		}
	})
}
