package identity_test

import (
	"context"
	"net/netip"
	"testing"

	"github.com/aurimasniekis/go-x/workload/identity"
)

func BenchmarkEnroll(b *testing.B) {
	e := newEnv(b)
	ctx := context.Background()
	for b.Loop() {
		enroll, _ := e.enrollment(b, claims("", "job"))
		if _, _, err := e.m.Enroll(ctx, enroll, netip.Addr{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAuthenticate(b *testing.B) {
	e := newEnv(b)
	raw, _ := e.lease(b, claims("", "job"))
	ctx := context.Background()
	for b.Loop() {
		if _, err := e.m.Authenticate(ctx, raw, netip.Addr{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkName(b *testing.B) {
	n := identity.Name{Tenant: "acme", WorkloadID: "build/42", LeaseID: "tok_01j9zyx"}
	for b.Loop() {
		if _, err := identity.ParseName(n.String()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenew(b *testing.B) {
	e := newEnv(b)
	raw, _ := e.lease(b, claims("", "job"))
	ctx := context.Background()
	for b.Loop() {
		if _, err := e.m.Renew(ctx, raw, netip.Addr{}); err != nil {
			b.Fatal(err)
		}
	}
}
