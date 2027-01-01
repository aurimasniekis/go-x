package ca

import (
	"crypto/x509"
	"net"
	"testing"
)

func TestWidens(t *testing.T) {
	t.Parallel()
	type list = []string
	old := &x509.Certificate{PermittedDNSDomains: list{"a.test", ".b.test"}, ExcludedDNSDomains: list{"x.a.test"}}
	tests := []struct {
		name  string
		cert  *x509.Certificate
		spec  Spec
		wider bool
	}{
		{"unconstrained before", &x509.Certificate{}, Spec{}, false},
		{"adding constraints", &x509.Certificate{}, Spec{PermittedDNS: list{"a.test"}}, false},
		{"same", old, Spec{PermittedDNS: list{"a.test", ".b.test"}, ExcludedDNS: list{"x.a.test"}}, false},
		{"narrower", old, Spec{PermittedDNS: list{"API.a.test", "c.b.test"}, ExcludedDNS: list{"a.test"}}, false},
		{"below a dotted one", old, Spec{PermittedDNS: list{".c.b.test"}}, false},
		{"excluded out of reach", old, Spec{PermittedDNS: list{".b.test"}}, false},
		{"nothing permitted", old, Spec{ExcludedDNS: list{"x.a.test"}}, true},
		{"another name", old, Spec{PermittedDNS: list{"c.test"}, ExcludedDNS: list{"x.a.test"}}, true},
		{"suffix is not below", old, Spec{PermittedDNS: list{"ba.test"}}, true},
		{"the apex of a dotted one", old, Spec{PermittedDNS: list{"b.test"}}, true},
		{"exclusion dropped", old, Spec{PermittedDNS: list{"a.test"}}, true},
		{"exclusion narrowed", old, Spec{PermittedDNS: list{"a.test"}, ExcludedDNS: list{".x.a.test"}}, true},
		{"permitted below the excluded", old, Spec{PermittedDNS: list{"y.x.a.test"}}, true},
		{"excluded with nothing permitted before", &x509.Certificate{ExcludedDNSDomains: list{"x.test"}}, Spec{}, true},
		{"mixed case permitted", &x509.Certificate{PermittedDNSDomains: list{"A.Test"}}, Spec{PermittedDNS: list{"api.a.TEST"}}, false},
		{"mixed case excluded", &x509.Certificate{ExcludedDNSDomains: list{"X.Test"}}, Spec{ExcludedDNS: list{"x.TEST"}}, false},
		{"mixed case reached", &x509.Certificate{ExcludedDNSDomains: list{"X.A.Test"}}, Spec{PermittedDNS: list{"a.test"}}, true},
		{"everything excluded", &x509.Certificate{ExcludedDNSDomains: list{""}}, Spec{PermittedDNS: list{"a.test"}}, true},
		{"server usage only", &x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, Spec{}, true},
		{
			"both usages", &x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}},
			Spec{},
			false,
		},
		{"any usage", &x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}, Spec{}, false},
		{"address constraints", &x509.Certificate{PermittedIPRanges: []*net.IPNet{{}}}, Spec{PermittedDNS: list{"a.test"}}, true},
		{"mail constraints", &x509.Certificate{ExcludedEmailAddresses: list{"a.test"}}, Spec{}, true},
		{"URI constraints", &x509.Certificate{PermittedURIDomains: list{"a.test"}}, Spec{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := widens(tt.spec, &genCerts{root: tt.cert})
			if got != tt.wider {
				t.Errorf("widens(%+v) = %v", tt.spec, got)
			}
		})
	}
}
