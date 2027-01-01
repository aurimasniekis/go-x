package ca

import (
	"crypto/x509"
	"slices"
	"strings"
)

// within reports whether every name the constraint n matches is matched by o.
// "example.com" matches the name and below, ".example.com" only below.
func within(n, o string) bool {
	n, o = strings.ToLower(n), strings.ToLower(o)
	// The empty constraint matches every name.
	if n == o || o == "" {
		return true
	}
	below, dotted := strings.CutPrefix(o, ".")
	name := strings.TrimPrefix(n, ".")
	if strings.HasSuffix(name, "."+below) {
		return true
	}
	// ".example.com" is within "example.com".
	return !dotted && name == below
}

func withinAny(n string, list []string) bool {
	return slices.ContainsFunc(list, func(o string) bool { return within(n, o) })
}

// hasNameConstraints reports whether cert limits any kind of name.
func hasNameConstraints(cert *x509.Certificate) bool {
	return len(cert.PermittedDNSDomains)+len(cert.ExcludedDNSDomains) > 0 || hasOtherConstraints(cert)
}

// A Spec cannot express constraints on addresses, mail or URIs.
func hasOtherConstraints(cert *x509.Certificate) bool {
	return len(cert.PermittedIPRanges)+len(cert.ExcludedIPRanges)+len(cert.PermittedEmailAddresses)+
		len(cert.ExcludedEmailAddresses)+len(cert.PermittedURIDomains)+len(cert.ExcludedURIDomains) > 0
}

// constrained reports whether a certificate of c limits any kind of name.
func constrained(c *genCerts) bool {
	return hasNameConstraints(c.root) || slices.ContainsFunc(c.chain, hasNameConstraints)
}

// limitsClients reports whether cert keeps client certificates from being
// issued below it.
func limitsClients(cert *x509.Certificate) bool {
	if len(cert.ExtKeyUsage)+len(cert.UnknownExtKeyUsage) == 0 {
		return false
	}
	return !slices.Contains(cert.ExtKeyUsage, x509.ExtKeyUsageAny) &&
		!slices.Contains(cert.ExtKeyUsage, x509.ExtKeyUsageClientAuth)
}

// widens reports whether a managed CA with the constraints of s may sign what
// the certificates of the generation c forbid.
func widens(s Spec, c *genCerts) bool {
	for _, cert := range append(slices.Clone(c.chain), c.root) {
		// A managed CA has no limit on usage.
		if hasOtherConstraints(cert) || limitsClients(cert) {
			return true
		}
		if len(cert.PermittedDNSDomains) > 0 {
			if len(s.PermittedDNS) == 0 ||
				slices.ContainsFunc(s.PermittedDNS, func(p string) bool { return !withinAny(p, cert.PermittedDNSDomains) }) {
				return true
			}
		}
		for _, excluded := range cert.ExcludedDNSDomains {
			if withinAny(excluded, s.ExcludedDNS) {
				continue
			}
			// Still forbidden if nothing permitted reaches it.
			reached := len(s.PermittedDNS) == 0 || slices.ContainsFunc(s.PermittedDNS, func(p string) bool {
				return within(p, excluded) || within(excluded, p)
			})
			if reached {
				return true
			}
		}
	}
	return false
}

// constraintsOf returns the name constraints of a generation that was not made
// from a Spec, as far as a Spec can hold them.
func constraintsOf(c *genCerts) Spec {
	var s Spec
	for _, cert := range append(slices.Clone(c.chain), c.root) {
		if s.PermittedDNS == nil {
			s.PermittedDNS = slices.Clone(cert.PermittedDNSDomains)
		}
		s.ExcludedDNS = append(s.ExcludedDNS, cert.ExcludedDNSDomains...)
	}
	return s
}

// isEmpty reports whether s states nothing about the CA itself.
func (s Spec) isEmpty() bool {
	return s.Name == "" && s.RootLifetime == 0 && s.IssuerLifetime == 0 &&
		len(s.PermittedDNS) == 0 && len(s.ExcludedDNS) == 0
}
