package credential

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
)

var (
	errHostName     = errors.New("not a lowercase host name, an IP address in canonical form or *.domain")
	errPublicSuffix = errors.New("a wildcard must not cover a public suffix")
)

// hostSet is the compiled form of Binding.Hosts.
type hostSet struct {
	exact    []string
	wildcard []string // the part after "*", with its leading dot
}

// match reports whether host, already lowercase and valid, is in the set.
func (s hostSet) match(host string) bool {
	if slices.Contains(s.exact, host) {
		return true
	}
	if isIP(host) {
		return false
	}
	label, rest, ok := strings.Cut(host, ".")
	return ok && label != "" && slices.Contains(s.wildcard, "."+rest)
}

func (s *hostSet) add(pattern string, publicSuffix func(string) bool) error {
	base, wild := strings.CutPrefix(pattern, "*.")
	if !wild {
		if !validHost(pattern) || pattern != strings.ToLower(pattern) {
			return errHostName
		}
		s.exact = append(s.exact, pattern)
		return nil
	}
	if !validName(base) || base != strings.ToLower(base) {
		return errHostName
	}
	if looksPublic(base) || publicSuffix != nil && publicSuffix(base) {
		return errPublicSuffix
	}
	s.wildcard = append(s.wildcard, "."+base)
	return nil
}

// looksPublic is a guess without the Public Suffix List: a single label (a
// top-level domain), or a well-known second level under a two-letter country
// code, such as co.uk or com.au.
func looksPublic(domain string) bool {
	second, tld, ok := strings.Cut(domain, ".")
	if !ok {
		return true
	}
	if len(tld) != 2 || strings.Contains(tld, ".") {
		return false
	}
	switch second {
	case "ac", "co", "com", "edu", "gov", "mil", "ne", "net", "or", "org":
		return true
	}
	return false
}

// validHost reports whether host is a DNS name or an IP address in canonical
// form. It accepts upper case.
func validHost(host string) bool {
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Zone() == "" && strings.EqualFold(a.String(), host)
	}
	return validName(host)
}

// validName accepts ASCII DNS names without a trailing dot. A name whose last
// label is a number is refused: some resolvers read it as an IPv4 address.
func validName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	var last string
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for i := range len(label) {
			if c := label[i]; !isAlnum(c) && c != '-' && c != '_' {
				return false
			}
		}
		last = label
	}
	return !isNumber(last)
}

func isNumber(label string) bool {
	digits := "0123456789"
	if rest, ok := strings.CutPrefix(strings.ToLower(label), "0x"); ok {
		label, digits = rest, "0123456789abcdef"
	}
	return strings.Trim(strings.ToLower(label), digits) == ""
}

func isIP(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}
