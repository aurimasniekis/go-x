package ca_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/pki/ca"
)

func BenchmarkCertificateCached(b *testing.B) {
	e := newEnv(b)
	create(b, e.m, "d", ca.Spec{})
	certificate(b, e.m, "d", "a.test")
	for b.Loop() {
		certificate(b, e.m, "d", "a.test")
	}
}

func BenchmarkIssue(b *testing.B) {
	e := newEnv(b)
	create(b, e.m, "d", ca.Spec{})
	r := ca.LeafRequest{Domain: "d", DNSNames: []string{"a.test"}}
	for b.Loop() {
		if _, err := e.m.Issue(b.Context(), r); err != nil {
			b.Fatal(err)
		}
	}
}
