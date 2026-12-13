package httpmw

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

// naiveResolve is the specification of Resolver.Resolve written the simple
// way: join every X-Forwarded-For line, split all entries, walk from right.
func naiveResolve(rs Resolver, remote string, xff []string, cf []string) netip.Addr {
	hop, ok := parseHop(remote)
	if !ok {
		return netip.Addr{}
	}
	if len(xff) > 0 {
		entries := strings.Split(strings.Join(xff, ","), ",")
		for i := len(entries) - 1; i >= 0 && contains(rs.Trusted, hop); i-- {
			a, ok := parseHop(entries[i])
			if !ok {
				break
			}
			hop = a
		}
	}
	if contains(rs.Cloudflare, hop) && len(cf) == 1 {
		if a, ok := parseHop(cf[0]); ok {
			return a
		}
	}
	return hop
}

func FuzzResolve(f *testing.F) {
	f.Add("10.0.0.1:80", "192.0.2.1, 203.0.113.7", "10.0.0.2", "")
	f.Add("[::ffff:10.0.0.1]:80", "203.0.113.7,,10.0.0.3", "", "")
	f.Add("198.51.100.4:1", "", "", "203.0.113.9")
	f.Add("10.0.0.1:80", "[2001:db8::1]:443, fe80::1%eth0", "junk", "")
	f.Add("10.0.0.1", " 10.0.0.9 ,\t2001:db8:ffff::2", "198.51.100.9", "[2001:db8::9]")
	rs := Resolver{
		Trusted:    []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8:ffff::/48")},
		Cloudflare: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")},
	}
	f.Fuzz(func(t *testing.T, remote, xff1, xff2, cf string) {
		r := &http.Request{RemoteAddr: remote, Header: http.Header{}}
		var lines, cfs []string
		for _, v := range []string{xff1, xff2} {
			if v != "" {
				lines = append(lines, v)
				r.Header.Add("X-Forwarded-For", v)
			}
		}
		if cf != "" {
			cfs = append(cfs, cf)
			r.Header.Add("Cf-Connecting-Ip", cf)
		}
		got := rs.Resolve(r)
		if want := naiveResolve(rs, remote, lines, cfs); got != want {
			t.Fatalf("Resolve = %v, naive = %v", got, want)
		}
		if got.IsValid() && (got.Is4In6() || got.Zone() != "") {
			t.Fatalf("Resolve = %v: mapped or zoned", got)
		}
	})
}

func FuzzParsePrefixes(f *testing.F) {
	for _, s := range []string{"10.0.0.0/8", "192.0.2.1", "::ffff:10.0.0.0/104", "2001:db8::/32", " x ", "fe80::1%a"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ps, err := ParsePrefixes(strings.Split(s, ",")...)
		if err != nil {
			return
		}
		for _, p := range ps {
			if !p.IsValid() || p != p.Masked() {
				t.Fatalf("%q: prefix %v not valid and masked", s, p)
			}
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				t.Fatalf("%q: prefix %v still mapped", s, p)
			}
		}
	})
}

func FuzzValidRequestID(f *testing.F) {
	for _, s := range []string{"", "abc", "01HF7YAT0004HMASW9NF6YY093", "a b", "x\ny", strings.Repeat("a", 65)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if !validRequestID(s) {
			return
		}
		if len(s) == 0 || len(s) > MaxRequestIDLen {
			t.Fatalf("%q accepted with length %d", s, len(s))
		}
		if strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f || strings.ContainsRune("\"',;:<>/\\%", r) }) {
			t.Fatalf("%q accepted with unsafe characters", s)
		}
	})
}
