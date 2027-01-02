package identity_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/workload/identity"
)

// No text but the issued tokens is accepted.
func FuzzToken(f *testing.F) {
	e := newEnv(f)
	enroll, _ := e.enrollment(f, claims("", "job"))
	raw, _ := e.lease(f, claims("", "job"))
	f.Add("")
	f.Add("wl_enroll_")
	f.Add("wl_lease_" + enroll[len("wl_enroll_"):])
	f.Add("wl_enroll_" + raw[len("wl_lease_"):])
	f.Fuzz(func(t *testing.T, s string) {
		if s == enroll || s == raw {
			return
		}
		ctx := context.Background()
		_, err := e.m.Authenticate(ctx, s, netip.Addr{})
		wantRefused(t, err)
		_, _, err = e.m.Enroll(ctx, s, netip.Addr{})
		wantRefused(t, err)
		_, err = e.m.Renew(ctx, s, netip.Addr{})
		wantRefused(t, err)
	})
}

// Different names never share a string, and every string reads back.
func FuzzName(f *testing.F) {
	f.Add("a", "b/c", "", "a/b", "c", "")
	f.Add("t", "w@l", "", "t", "w", "l")
	f.Add("", "%2F", "x", "", "/", "x")
	f.Fuzz(func(t *testing.T, tenant, id, lease, tenant2, id2, lease2 string) {
		a := identity.Name{Tenant: tenant, WorkloadID: id, LeaseID: lease}
		b := identity.Name{Tenant: tenant2, WorkloadID: id2, LeaseID: lease2}
		s := a.String()
		if s == "" {
			return
		}
		if back, err := identity.ParseName(s); err != nil || back != a {
			t.Fatalf("ParseName(%q) = %+v, %v, want %+v", s, back, err, a)
		}
		if a != b && s == b.String() {
			t.Fatalf("%#v and %#v are both %q", a, b, s)
		}
	})
}

// A string that parses is the one spelling of its name.
func FuzzParseName(f *testing.F) {
	for _, s := range []string{"acme/job", "/job@tok_1", "a%2Fb/c%40d@e%25", "a%2fb/c", "a/b@", "a/b/c"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		n, err := identity.ParseName(s)
		if err != nil {
			if !errors.Is(err, identity.ErrInvalidName) {
				t.Fatalf("ParseName(%q): %v", s, err)
			}
			return
		}
		if got := n.String(); got != s {
			t.Fatalf("%q parsed to %+v, which is %q", s, n, got)
		}
	})
}

// Accepted claims survive a JSON store unchanged, and revoking one workload
// never touches another.
func FuzzClaims(f *testing.F) {
	f.Add("t", "w", "k", "v", "t/w", "")
	f.Add("", "a/b", "", "", "a", "b")
	f.Add("%2F", "<&>", "k", "\xe2\x80\xa8", "/", "<&>")
	f.Fuzz(func(t *testing.T, tenant, id, key, value, otherTenant, otherID string) {
		e := newEnv(t)
		c := identity.Claims{WorkloadID: id, Tenant: tenant, Attributes: map[string]string{key: value}}
		enroll, _, err := e.m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: c})
		if err != nil {
			return
		}
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		var back identity.Claims
		if err := json.Unmarshal(data, &back); err != nil || !reflect.DeepEqual(back, c) {
			t.Fatalf("%q became %+v, %v", data, back, err)
		}
		if tenant == otherTenant && id == otherID {
			return
		}
		if _, err := e.m.Revoke(t.Context(), otherTenant, otherID); err != nil {
			return
		}
		if _, _, err := e.m.Enroll(t.Context(), enroll, netip.Addr{}); err != nil {
			t.Fatalf("revoking (%q, %q) ended (%q, %q): %v", otherTenant, otherID, tenant, id, err)
		}
	})
}
