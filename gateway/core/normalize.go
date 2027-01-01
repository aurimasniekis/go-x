package gateway

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	errHost = errors.New("gateway: invalid host")
	errPath = errors.New("gateway: invalid path")
)

// authority is a normalized host and port.
type authority struct {
	host string
	port uint16
	ip   bool
}

// string returns the form for a Host header and a URL: the port is left out
// when it is def.
func (a authority) string(def uint16) string {
	h := a.host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	if a.port == def {
		return h
	}
	return h + ":" + strconv.Itoa(int(a.port))
}

// parseAuthority normalizes "host", "host:port" or "[v6]:port". def is the port
// of a value without one; zero means the port is required.
func parseAuthority(s string, def uint16) (authority, error) {
	var a authority
	var (
		host, port string
		hasPort    bool
	)
	bracket := strings.HasPrefix(s, "[")
	if bracket {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return a, errHost
		}
		host = s[1:end]
		if rest := s[end+1:]; rest != "" {
			if rest[0] != ':' {
				return a, errHost
			}
			port, hasPort = rest[1:], true
		}
	} else {
		host, port, hasPort = strings.Cut(s, ":")
	}

	a.port = def
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || port[0] == '0' {
			return a, errHost
		}
		a.port = uint16(n)
	}
	if a.port == 0 {
		return a, errHost
	}

	if bracket {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || ip.Is4In6() || ip.Zone() != "" {
			return a, errHost
		}
		a.host, a.ip = ip.String(), true
		return a, nil
	}
	name, isIP, err := normalizeName(host)
	if err != nil {
		return a, err
	}
	a.host, a.ip = name, isIP
	return a, nil
}

// normalizeName lowercases an ASCII host name or dotted IPv4 address and drops
// one trailing dot.
func normalizeName(s string) (string, bool, error) {
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 253 {
		return "", false, errHost
	}
	for i := range len(s) {
		switch c := s[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_', c == '.':
		default:
			return "", false, errHost
		}
	}
	s = strings.ToLower(s) // s is ASCII here
	labels := strings.Split(s, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", false, errHost
		}
	}
	// A name whose last label is a number is read as an address by some
	// resolvers (127.1, 0x7f.0.0.1), so only the dotted decimal form passes.
	if last := labels[len(labels)-1]; strings.HasPrefix(last, "0x") || strings.Trim(last, "0123456789") == "" {
		ip, err := netip.ParseAddr(s)
		if err != nil || !ip.Is4() {
			return "", false, errHost
		}
		return s, true, nil
	}
	return s, false, nil
}

// target is a normalized path and query.
type target struct {
	path    string // percent-encoded, as sent
	decoded string
	query   string
}

// parseTarget normalizes an origin-form request target ("/path?query").
func parseTarget(raw string) (target, error) {
	var t target
	path, query, _ := strings.Cut(raw, "?")
	if !strings.HasPrefix(path, "/") {
		return t, errPath
	}
	for i := range len(query) {
		if c := query[i]; c <= ' ' || c >= 0x7f || c == '#' {
			return t, errPath
		}
	}

	var b strings.Builder
	b.Grow(len(path))
	for i := 0; i < len(path); i++ {
		switch c := path[i]; {
		case c == '%':
			if i+2 >= len(path) {
				return t, errPath
			}
			n, err := strconv.ParseUint(path[i+1:i+3], 16, 8)
			if err != nil {
				return t, errPath
			}
			i += 2
			d := byte(n)
			switch {
			case d == '/' || d == '\\' || d < 0x20 || d == 0x7f:
				return t, errPath
			case unreserved(d):
				b.WriteByte(d)
			default:
				escape(&b, d)
			}
		case c <= ' ' || c >= 0x7f || c == '\\' || c == '#':
			return t, errPath
		case unreserved(c) || strings.IndexByte("/!$&'()*+,;=:@[]", c) >= 0:
			b.WriteByte(c)
		default:
			escape(&b, c)
		}
	}
	t.path, t.query = b.String(), query

	decoded, err := url.PathUnescape(t.path)
	if err != nil || !utf8.ValidString(decoded) {
		return t, errPath // overlong UTF-8 forms of "/" and "." end up here
	}
	t.decoded = decoded

	segments := strings.Split(decoded[1:], "/")
	for i, s := range segments {
		if s == "" && i != len(segments)-1 {
			return t, errPath // "//": some servers merge slashes, others do not
		}
		s, _, _ = strings.Cut(s, ";") // "..;" is ".." to some servers
		if s == "." || s == ".." {
			return t, errPath
		}
	}
	return t, nil
}

func unreserved(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

func escape(b *strings.Builder, c byte) {
	const hex = "0123456789ABCDEF"
	b.WriteByte('%')
	b.WriteByte(hex[c>>4])
	b.WriteByte(hex[c&0xf])
}

// validMethod accepts an upper case method name.
func validMethod(m string) bool {
	if m == "" || len(m) > 32 {
		return false
	}
	for i := range len(m) {
		if c := m[i]; (c < 'A' || c > 'Z') && c != '-' {
			return false
		}
	}
	return true
}
