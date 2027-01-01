package identity_test

import (
	"context"
	"maps"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/workload/identity"
)

func TestEnroll(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	want := identity.Claims{WorkloadID: "job-1", Tenant: "t1", Parent: "ci", Attributes: map[string]string{"a": "b"}}
	enroll, en := e.enrollment(t, want)
	if !strings.HasPrefix(enroll, "wl_enroll_") || en.ExpiresAt != start.Add(identity.DefaultEnrollmentTTL) {
		t.Fatalf("enrollment = %q %+v", enroll[:10], en)
	}
	raw, l, err := e.m.Enroll(ctx, enroll, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, "wl_lease_") || l.ExpiresAt != start.Add(identity.DefaultLeaseTTL) ||
		l.CreatedAt != start || !reflect.DeepEqual(l.Claims, want) {
		t.Fatalf("lease = %+v", l)
	}
	got, err := e.m.Authenticate(ctx, raw, noAddr)
	if err != nil || !reflect.DeepEqual(got, l) {
		t.Fatalf("Authenticate = %+v, %v", got, err)
	}
	// Using the enrollment revoked it; a child lease would be refused.
	if rs := e.allLeases(t); len(rs) != 1 || rs[0].ParentID != "" {
		t.Fatalf("lease records = %+v", rs)
	}
	_, _, err = e.m.Enroll(ctx, enroll, noAddr)
	wantRefused(t, err)
	if n := len(e.allLeases(t)); n != 1 {
		t.Fatalf("a used enrollment left %d lease records", n)
	}
}

func TestEnrollParallelGivesOneLease(t *testing.T) {
	t.Parallel()
	const n = 16
	rec := &recorder{}
	st := newStore()
	// The barrier holds every call after it has passed the token check and
	// stored its lease, so all of them race to use the enrollment.
	leases := &barrierStore{hooked: newStore(), waiting: n, open: make(chan struct{})}
	m, err := identity.New(st, leases, identity.WithAudit(rec))
	if err != nil {
		t.Fatal(err)
	}
	enroll, _, err := m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: claims("", "job")})
	if err != nil {
		t.Fatal(err)
	}
	// Bounds the barrier; the passing test never waits for it.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		winners []string
	)
	for range n {
		wg.Go(func() {
			raw, _, err := m.Enroll(ctx, enroll, noAddr)
			if err != nil {
				if err != identity.ErrInvalid { //nolint:errorlint // it must not be wrapped
					t.Error(err)
				}
				return
			}
			mu.Lock()
			defer mu.Unlock()
			winners = append(winners, raw)
		})
	}
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("%d calls enrolled, want 1", len(winners))
	}
	if _, err := m.Authenticate(t.Context(), winners[0], noAddr); err != nil {
		t.Fatal(err)
	}
	ls, err := m.List(t.Context(), "", "job")
	if err != nil || len(ls) != 1 {
		t.Fatalf("List = %d leases, %v", len(ls), err)
	}
	if got := rec.actions(); len(got) != 2 {
		t.Fatalf("events = %v, want one enrollment created and one used", got)
	}
}

// barrierStore makes every Insert wait until all callers have stored.
type barrierStore struct {
	*hooked
	mu      sync.Mutex
	waiting int
	open    chan struct{}
}

func (s *barrierStore) Insert(ctx context.Context, r token.Record[identity.Claims], d []byte) error {
	err := s.MemoryStore.Insert(ctx, r, d)
	s.mu.Lock()
	s.waiting--
	if s.waiting == 0 {
		close(s.open)
	}
	s.mu.Unlock()
	select {
	case <-s.open:
	case <-ctx.Done(): // a caller that never stores ends the test, not hangs it
	}
	return err
}

func TestEnrollRefusals(t *testing.T) {
	t.Parallel()
	inside := netip.MustParseAddr("192.0.2.7")
	tests := []struct {
		name  string
		cidrs []netip.Prefix
		after time.Duration
		ip    netip.Addr
		token func(enroll, lease string) string
	}{
		{name: "empty", token: func(string, string) string { return "" }},
		{name: "garbage", token: func(string, string) string { return "wl_enroll_nope" }},
		{name: "unknown", token: func(e, _ string) string { return e[:len(e)-4] + "AAAA" }},
		{name: "a lease token", token: func(_, l string) string { return l }},
		{name: "expired", after: identity.DefaultEnrollmentTTL},
		{name: "outside CIDRs", cidrs: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}, ip: netip.MustParseAddr("198.51.100.1")},
		{name: "address unknown", cidrs: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			_, other := e.lease(t, claims("", "other"))
			otherRaw, _ := e.lease(t, claims("", "other"))
			enroll, _, err := e.m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: claims("", "job"), CIDRs: tt.cidrs})
			if err != nil {
				t.Fatal(err)
			}
			e.clock.Add(tt.after)
			if tt.token != nil {
				enroll = tt.token(enroll, otherRaw)
			}
			before := len(e.allLeases(t))
			_, _, err = e.m.Enroll(t.Context(), enroll, tt.ip)
			wantRefused(t, err)
			if len(e.allLeases(t)) != before {
				t.Fatalf("a refused enrollment stored a lease (other %s)", other.ID)
			}
		})
	}
	t.Run("inside CIDRs, lease bound too", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		cidrs := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
		enroll, en, err := e.m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: claims("", "job"), CIDRs: cidrs})
		if err != nil || !reflect.DeepEqual(en.CIDRs, cidrs) {
			t.Fatalf("CIDRs = %v, %v", en.CIDRs, err)
		}
		raw, _, err := e.m.Enroll(t.Context(), enroll, inside)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.m.Authenticate(t.Context(), raw, inside); err != nil {
			t.Fatal(err)
		}
		_, err = e.m.Authenticate(t.Context(), raw, netip.MustParseAddr("198.51.100.1"))
		wantRefused(t, err)
		_, err = e.m.Renew(t.Context(), raw, netip.MustParseAddr("198.51.100.1"))
		wantRefused(t, err)
	})
}

func TestClaimsCannotBeChanged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	in := claims("t1", "job")
	original := maps.Clone(in.Attributes)
	enroll, en := e.enrollment(t, in)
	in.Attributes["project"] = "changed by the creator"
	en.Claims.Attributes["project"] = "changed in the returned enrollment"
	raw, l, err := e.m.Enroll(ctx, enroll, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	check := func(step string, c identity.Claims) {
		t.Helper()
		if !maps.Equal(c.Attributes, original) {
			t.Fatalf("%s: attributes = %v", step, c.Attributes)
		}
		c.Attributes["project"] = "changed after " + step
	}
	check("Enroll", l.Claims)
	l, err = e.m.Authenticate(ctx, raw, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	check("Authenticate", l.Claims)
	l, err = e.m.Validate(ctx, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("Validate", l.Claims)
	l, err = e.m.Renew(ctx, raw, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	check("Renew", l.Claims)
	ls, err := e.m.List(ctx, "t1", "job")
	if err != nil {
		t.Fatal(err)
	}
	check("List", ls[0].Claims)
	l, err = e.m.Authenticate(ctx, raw, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	check("the end", l.Claims)
}

func TestClaimsLimits(t *testing.T) {
	t.Parallel()
	long := func(n int) string { return strings.Repeat("x", n) }
	attrs := func(n int) map[string]string {
		m := map[string]string{}
		for i := range n {
			m[long(i+1)] = ""
		}
		return m
	}
	tests := []struct {
		name string
		c    identity.Claims
		ok   bool
	}{
		{"minimal", identity.Claims{WorkloadID: "a"}, true},
		{"at every limit", identity.Claims{
			WorkloadID: long(identity.MaxIDLen), Tenant: long(identity.MaxIDLen), Parent: long(identity.MaxIDLen),
			Attributes: map[string]string{long(identity.MaxAttributeKeyLen): long(identity.MaxAttributeValueLen)},
		}, true},
		{"most attributes", identity.Claims{WorkloadID: "a", Attributes: attrs(identity.MaxAttributes)}, true},
		{"no workload ID", identity.Claims{}, false},
		{"long workload ID", identity.Claims{WorkloadID: long(identity.MaxIDLen + 1)}, false},
		{"long tenant", identity.Claims{WorkloadID: "a", Tenant: long(identity.MaxIDLen + 1)}, false},
		{"long parent", identity.Claims{WorkloadID: "a", Parent: long(identity.MaxIDLen + 1)}, false},
		{"control character", identity.Claims{WorkloadID: "a\n"}, false},
		{"invalid UTF-8", identity.Claims{WorkloadID: "a", Tenant: "\xff"}, false},
		{"too many attributes", identity.Claims{WorkloadID: "a", Attributes: attrs(identity.MaxAttributes + 1)}, false},
		{"empty key", identity.Claims{WorkloadID: "a", Attributes: map[string]string{"": "v"}}, false},
		{"long key", identity.Claims{WorkloadID: "a", Attributes: map[string]string{long(identity.MaxAttributeKeyLen + 1): "v"}}, false},
		{"bad key", identity.Claims{WorkloadID: "a", Attributes: map[string]string{"\x00": "v"}}, false},
		{"long value", identity.Claims{WorkloadID: "a", Attributes: map[string]string{"k": long(identity.MaxAttributeValueLen + 1)}}, false},
		{"bad value", identity.Claims{WorkloadID: "a", Attributes: map[string]string{"k": "\x7f"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			_, _, err := e.m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: tt.c})
			if tt.ok != (err == nil) {
				t.Fatalf("error = %v", err)
			}
			if !tt.ok {
				wantErr(t, err, identity.ErrInvalidClaims)
			}
		})
	}
}

func TestEnrollmentInput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   identity.EnrollmentInput
		want error
		ttl  time.Duration
	}{
		{name: "default", ttl: identity.DefaultEnrollmentTTL},
		{name: "shortest", in: identity.EnrollmentInput{TTL: identity.MinTTL}, ttl: identity.MinTTL},
		{name: "longest", in: identity.EnrollmentInput{TTL: identity.DefaultEnrollmentTTL}, ttl: identity.DefaultEnrollmentTTL},
		{name: "too short", in: identity.EnrollmentInput{TTL: identity.MinTTL - 1}, want: identity.ErrInvalidTTL},
		{name: "negative", in: identity.EnrollmentInput{TTL: -time.Hour}, want: identity.ErrInvalidTTL},
		{name: "too long", in: identity.EnrollmentInput{TTL: identity.DefaultEnrollmentTTL + 1}, want: identity.ErrInvalidTTL},
		{name: "broad CIDR", in: identity.EnrollmentInput{CIDRs: []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0")}}, want: token.ErrInvalidCIDR},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.in.Claims = claims("", "job")
			_, en, err := e.m.CreateEnrollment(t.Context(), tt.in)
			if tt.want != nil {
				wantErr(t, err, tt.want)
				return
			}
			if err != nil || en.ExpiresAt.Sub(en.CreatedAt) != tt.ttl {
				t.Fatalf("lifetime = %s, %v", en.ExpiresAt.Sub(en.CreatedAt), err)
			}
		})
	}
}
