package identity_test

import (
	"context"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/workload/identity"
)

func TestAuthenticateRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		token func(t *testing.T, e *env, raw string, l identity.Lease) string
	}{
		{"empty", func(*testing.T, *env, string, identity.Lease) string { return "" }},
		{"expired at the boundary", func(_ *testing.T, e *env, raw string, _ identity.Lease) string {
			e.clock.Add(identity.DefaultLeaseTTL)
			return raw
		}},
		{"revoked", func(t *testing.T, e *env, raw string, l identity.Lease) string {
			t.Helper()
			if err := e.m.RevokeLease(t.Context(), "", l.ID); err != nil {
				t.Fatal(err)
			}
			return raw
		}},
		{"enrollment token", func(t *testing.T, e *env, _ string, _ identity.Lease) string {
			t.Helper()
			enroll, _ := e.enrollment(t, claims("", "job"))
			return enroll
		}},
		// A token of the lease format that this package did not issue.
		{"foreign record", func(t *testing.T, e *env, _ string, _ identity.Lease) string {
			t.Helper()
			return foreign(t, e, "")
		}},
		{"record without a workload", func(t *testing.T, e *env, _ string, _ identity.Lease) string {
			t.Helper()
			tm := rawManager(t, e)
			raw, _, err := tm.Issue(t.Context(), token.IssueInput[identity.Claims]{Purpose: "workload.lease"})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}},
		{"record without an expiry", func(t *testing.T, e *env, _ string, _ identity.Lease) string {
			t.Helper()
			tm := rawManager(t, e, token.WithNeverExpires(true))
			raw, _, err := tm.Issue(t.Context(), token.IssueInput[identity.Claims]{
				Purpose: "workload.lease", Scope: claims("", "job"), NeverExpires: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			raw, l := e.lease(t, claims("", "job"))
			raw = tt.token(t, e, raw, l)
			_, err := e.m.Authenticate(t.Context(), raw, noAddr)
			wantRefused(t, err)
			_, err = e.m.Renew(t.Context(), raw, noAddr)
			wantRefused(t, err)
		})
	}
}

// rawManager issues tokens of the lease format straight into the lease store.
func rawManager(tb testing.TB, e *env, opts ...token.Option) *token.Manager[identity.Claims] {
	tb.Helper()
	tm, err := token.NewManager(token.MustFormat(identity.DefaultTokenPrefix, "lease"), e.leases,
		append(opts, token.WithClock(e.clock.Now))...)
	if err != nil {
		tb.Fatal(err)
	}
	return tm
}

// foreign stores a lease-format record of another purpose.
func foreign(tb testing.TB, e *env, tenant string) string {
	tb.Helper()
	raw, _, err := rawManager(tb, e).Issue(tb.Context(), token.IssueInput[identity.Claims]{
		Purpose: "other", Scope: claims(tenant, "job"),
	})
	if err != nil {
		tb.Fatal(err)
	}
	return raw
}

func TestValidate(t *testing.T) {
	t.Parallel()
	st := newStore()
	m, err := identity.New(st, st)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	enroll, en, err := m.CreateEnrollment(ctx, identity.EnrollmentInput{Claims: claims("", "job")})
	if err != nil {
		t.Fatal(err)
	}
	// One store for both: an enrollment ID is not a lease.
	_, err = m.Validate(ctx, en.ID)
	wantRefused(t, err)
	wantErr(t, m.RevokeLease(ctx, "", en.ID), identity.ErrNotFound)
	_, err = m.Authenticate(ctx, enroll, noAddr)
	wantRefused(t, err)
	ls, err := m.List(ctx, "", "")
	if err != nil || len(ls) != 0 {
		t.Fatalf("List = %v, %v", ls, err)
	}
	_, l, err := m.Enroll(ctx, enroll, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.Validate(ctx, l.ID); err != nil || got.ID != l.ID {
		t.Fatalf("Validate = %+v, %v", got, err)
	}
	ens, err := m.ListEnrollments(ctx, "", "")
	if err != nil || len(ens) != 0 {
		t.Fatalf("ListEnrollments = %v, %v", ens, err)
	}
	_, err = m.Validate(ctx, "tok_unknown")
	wantRefused(t, err)
	if err := m.RevokeLease(ctx, "", l.ID); err != nil {
		t.Fatal(err)
	}
	_, err = m.Validate(ctx, l.ID)
	wantRefused(t, err)
}

func TestRenew(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	raw, l := e.lease(t, claims("", "job"))
	e.clock.Add(10 * time.Minute)
	got, err := e.m.Renew(t.Context(), raw, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != l.ID || got.ExpiresAt != e.clock.Now().Add(identity.DefaultLeaseTTL) || got.CreatedAt != l.CreatedAt {
		t.Fatalf("renewed = %+v", got)
	}
	e.clock.Add(10 * time.Minute) // past the first expiry
	if _, err := e.m.Authenticate(t.Context(), raw, noAddr); err != nil {
		t.Fatal(err)
	}
}

// The lease is checked again inside the update that moves its expiry.
func TestRenewCannotRevive(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		interrupt func(t *testing.T, e *env, l identity.Lease)
	}{
		{"revoked after the token check", func(t *testing.T, e *env, l identity.Lease) {
			t.Helper()
			if err := e.m.RevokeLease(t.Context(), "", l.ID); err != nil {
				t.Error(err)
			}
		}},
		{"expired after the token check", func(_ *testing.T, e *env, _ identity.Lease) {
			e.clock.Add(identity.DefaultLeaseTTL)
		}},
		{"removed after the token check", func(_ *testing.T, e *env, _ identity.Lease) {
			e.leases.fail["update"] = token.ErrNotFound
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			raw, l := e.lease(t, claims("", "job"))
			e.leases.before["update"] = func() { tt.interrupt(t, e, l) }
			_, err := e.m.Renew(t.Context(), raw, noAddr)
			wantRefused(t, err)
			if rs := e.allLeases(t); rs[0].ExpiresAt != l.ExpiresAt {
				t.Fatalf("expiry moved to %s", rs[0].ExpiresAt)
			}
		})
	}
}

func TestMaxLifetime(t *testing.T) {
	t.Parallel()
	e := newEnv(t, identity.WithLeaseTTL(10*time.Minute), identity.WithMaxLifetime(25*time.Minute))
	raw, l := e.lease(t, claims("", "job"))
	end := l.CreatedAt.Add(25 * time.Minute)
	for _, want := range []time.Time{start.Add(18 * time.Minute), end, end} {
		e.clock.Add(8 * time.Minute)
		got, err := e.m.Renew(t.Context(), raw, noAddr)
		if err != nil || got.ExpiresAt != want {
			t.Fatalf("expires %s, %v; want %s", got.ExpiresAt, err, want)
		}
	}
	e.clock.Add(time.Minute)
	_, err := e.m.Renew(t.Context(), raw, noAddr)
	wantRefused(t, err)
}

func TestLoweredMaxLifetime(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	raw, l := e.lease(t, claims("", "job"))
	e.clock.Add(5 * time.Minute)
	strict := e.manager(t, identity.WithLeaseTTL(time.Minute), identity.WithMaxLifetime(5*time.Minute))
	_, err := strict.Renew(t.Context(), raw, noAddr)
	wantRefused(t, err)
	if rs := e.allLeases(t); rs[0].ExpiresAt != l.ExpiresAt {
		t.Fatalf("expiry moved to %s", rs[0].ExpiresAt)
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, a := e.lease(t, claims("t1", "a"))
	e.clock.Add(time.Second)
	_, b := e.lease(t, claims("t1", "b"))
	e.lease(t, claims("t2", "a"))
	e.lease(t, claims("", "a"))
	_, gone := e.lease(t, claims("t1", "a"))
	if err := e.m.RevokeLease(ctx, "t1", gone.ID); err != nil {
		t.Fatal(err)
	}
	foreign(t, e, "t1")
	e.enrollment(t, claims("t1", "a"))
	e.enrollment(t, claims("t2", "a"))
	ids := func(tenant, workload string) []string {
		t.Helper()
		ls, err := e.m.List(ctx, tenant, workload)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range ls {
			if l.Claims.Tenant != tenant {
				t.Fatalf("List(%q) returned tenant %q", tenant, l.Claims.Tenant)
			}
			out = append(out, l.ID)
		}
		return out
	}
	for _, ignore := range []bool{false, true} {
		// A store that ignores the filter must not widen the answer.
		e.leases.ignoreFilter, e.enrollments.ignoreFilter = ignore, ignore
		if got := ids("t1", ""); !slices.Equal(got, []string{a.ID, b.ID}) {
			t.Fatalf("t1 = %v", got)
		}
		if got := ids("t1", "b"); !slices.Equal(got, []string{b.ID}) {
			t.Fatalf("t1/b = %v", got)
		}
		if got := ids("", ""); len(got) != 1 {
			t.Fatalf("no tenant = %v", got)
		}
		ens, err := e.m.ListEnrollments(ctx, "t1", "")
		if err != nil || len(ens) != 1 || ens[0].Claims.Tenant != "t1" {
			t.Fatalf("enrollments = %v, %v", ens, err)
		}
	}
	e.clock.Add(identity.DefaultLeaseTTL)
	if got := ids("t1", ""); got != nil {
		t.Fatalf("expired leases listed: %v", got)
	}
	for _, call := range []func(context.Context) error{
		func(ctx context.Context) error { _, err := e.m.List(ctx, "\n", ""); return err },
		func(ctx context.Context) error { _, err := e.m.List(ctx, "", "\n"); return err },
		func(ctx context.Context) error { _, err := e.m.ListEnrollments(ctx, "\n", ""); return err },
	} {
		wantErr(t, call(ctx), identity.ErrInvalidClaims)
	}
}

// Revoke leaves the workload owner's other records alone even when the store
// ignores the purpose filter.
func TestRevokeSparesForeignRecords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, l := e.lease(t, claims("", "job"))
	tm := rawManager(t, e)
	raw, _, err := tm.Issue(t.Context(), token.IssueInput[identity.Claims]{
		OwnerID: e.allLeases(t)[0].OwnerID, Purpose: "other", Scope: claims("", "job"),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.leases.ignoreFilter = true
	got, err := e.m.Revoke(t.Context(), "", "job")
	if err != nil || !slices.Equal(got.LeaseIDs, []string{l.ID}) {
		t.Fatalf("revocation = %+v, %v", got, err)
	}
	if _, err := tm.Authenticate(t.Context(), raw, noAddr); err != nil {
		t.Fatalf("foreign record: %v", err)
	}
}

func TestStoreErrors(t *testing.T) {
	t.Parallel()
	type tokens struct {
		enroll, lease string
		l             identity.Lease
	}
	enroll := func(e *env, tk tokens) error {
		_, _, err := e.m.Enroll(context.Background(), tk.enroll, netip.Addr{})
		return err
	}
	revoke := func(e *env, _ tokens) error {
		_, err := e.m.Revoke(context.Background(), "", "job")
		return err
	}
	tests := []struct {
		name   string
		leases bool // the failing store
		op     string
		call   func(e *env, tk tokens) error
	}{
		{"create", false, "insert", func(e *env, _ tokens) error {
			_, _, err := e.m.CreateEnrollment(context.Background(), identity.EnrollmentInput{Claims: claims("", "job")})
			return err
		}},
		{"enroll lookup", false, "bydigest", enroll},
		{"enroll issue", true, "insert", enroll},
		{"enroll consume", false, "consume", enroll},
		{"authenticate", true, "bydigest", func(e *env, tk tokens) error {
			_, err := e.m.Authenticate(context.Background(), tk.lease, netip.Addr{})
			return err
		}},
		{"validate", true, "get", func(e *env, tk tokens) error {
			_, err := e.m.Validate(context.Background(), tk.l.ID)
			return err
		}},
		{"renew", true, "update", func(e *env, tk tokens) error {
			_, err := e.m.Renew(context.Background(), tk.lease, netip.Addr{})
			return err
		}},
		{"revoke enrollments", false, "list", revoke},
		{"revoke leases", true, "list", revoke},
		{"revoke lease lookup", true, "get", func(e *env, tk tokens) error {
			return e.m.RevokeLease(context.Background(), "", tk.l.ID)
		}},
		{"revoke lease", true, "revoke", func(e *env, tk tokens) error {
			return e.m.RevokeLease(context.Background(), "", tk.l.ID)
		}},
		{"list", true, "list", func(e *env, _ tokens) error {
			_, err := e.m.List(context.Background(), "", "")
			return err
		}},
		{"list enrollments", false, "list", func(e *env, _ tokens) error {
			_, err := e.m.ListEnrollments(context.Background(), "", "")
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			var tk tokens
			tk.lease, tk.l = e.lease(t, claims("", "job"))
			tk.enroll, _ = e.enrollment(t, claims("", "job"))
			st := e.enrollments
			if tt.leases {
				st = e.leases
			}
			st.fail[tt.op] = errStore
			err := tt.call(e, tk)
			wantErr(t, err, errStore)
			if tt.name == "enroll consume" {
				// The lease stored before the failure does not stay.
				delete(st.fail, tt.op)
				if n := e.leaseCount(t, ""); n != 1 {
					t.Fatalf("%d leases", n)
				}
			}
		})
	}
}
