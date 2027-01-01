package identity_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/workload/identity"
)

// hungStore blocks every List until its context ends.
type hungStore struct{ *hooked }

func (s hungStore) List(ctx context.Context, _ token.Filter) ([]token.Record[identity.Claims], error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRevokeWithHungEnrollmentStore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var hook []identity.Revocation
		m, err := identity.New(hungStore{newStore()}, newStore(), identity.WithOnRevoke(
			func(_ context.Context, r identity.Revocation) { hook = append(hook, r) }))
		if err != nil {
			t.Fatal(err)
		}
		enroll, _, err := m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: claims("", "job")})
		if err != nil {
			t.Fatal(err)
		}
		raw, l, err := m.Enroll(t.Context(), enroll, noAddr)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		got, err := m.Revoke(t.Context(), "", "job")
		wantErr(t, err, context.DeadlineExceeded)
		if took := time.Since(began); took != 10*time.Second {
			t.Errorf("took %s", took)
		}
		_, authErr := m.Authenticate(t.Context(), raw, noAddr)
		wantRefused(t, authErr)
		if !slices.Equal(got.LeaseIDs, []string{l.ID}) || len(hook) != 1 || !errors.Is(hook[0].Err, context.DeadlineExceeded) {
			t.Errorf("revocation %+v, hook %+v", got, hook)
		}
	})
}

func TestRevokeLeasesWhenEnrollmentsFail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	raw, _ := e.lease(t, claims("", "job"))
	e.enrollments.fail["list"] = errStore
	_, err := e.m.Revoke(t.Context(), "", "job")
	wantErr(t, err, errStore)
	_, err = e.m.Authenticate(t.Context(), raw, noAddr)
	wantRefused(t, err)
}

// Expired leases are revoked too, after the working ones.
func TestRevokeOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var expired []string
	for range 3 {
		_, l := e.lease(t, claims("", "job"))
		expired = append(expired, l.ID)
	}
	e.clock.Add(time.Hour)
	_, live := e.lease(t, claims("", "job"))
	e.leases.revoked = nil

	got, err := e.m.Revoke(t.Context(), "", "job")
	if err != nil {
		t.Fatal(err)
	}
	want := append([]string{live.ID}, expired...)
	if !slices.Equal(e.leases.revoked, want) || !slices.Equal(got.LeaseIDs, want) {
		t.Fatalf("revoked %v, want %v", e.leases.revoked, want)
	}
	for _, r := range e.allLeases(t) {
		if !r.Revoked() {
			t.Errorf("%s is not revoked", r.ID)
		}
	}
}

func TestRevocationError(t *testing.T) {
	t.Parallel()
	var hook []identity.Revocation
	e := newEnv(t, identity.WithOnRevoke(func(_ context.Context, r identity.Revocation) { hook = append(hook, r) }))
	_, l := e.lease(t, claims("t", "job"))

	e.leases.fail["list"] = errStore
	got, err := e.m.Revoke(t.Context(), "t", "job")
	wantErr(t, err, errStore)
	if len(hook) != 1 || len(hook[0].LeaseIDs) != 0 || hook[0].Err != err || got.Err != err { //nolint:errorlint // the same value
		t.Fatalf("hook %+v, result %+v, error %v", hook, got, err)
	}
	delete(e.leases.fail, "list")

	e.leases.fail["revoke"] = errStore
	err = e.m.RevokeLease(t.Context(), "t", l.ID)
	wantErr(t, err, errStore)
	if len(hook) != 2 || hook[1].Err != err || hook[1].WorkloadID != "job" { //nolint:errorlint // the same value
		t.Fatalf("hook %+v, error %v", hook, err)
	}
	delete(e.leases.fail, "revoke")

	if _, err := e.m.Revoke(t.Context(), "t", "job"); err != nil || hook[2].Err != nil {
		t.Fatalf("hook %+v, error %v", hook[2], err)
	}
}

// orderSink notes when it is written to, and refuses a context that has ended.
type orderSink struct{ calls *[]string }

func (s orderSink) Record(ctx context.Context, e audit.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	*s.calls = append(*s.calls, e.Action)
	return nil
}

func TestHookRunsBeforeAudit(t *testing.T) {
	t.Parallel()
	var calls []string
	e := newEnv(t, identity.WithAudit(orderSink{&calls}),
		identity.WithOnRevoke(func(context.Context, identity.Revocation) { calls = append(calls, "hook") }))
	_, l := e.lease(t, claims("", "job"))
	calls = nil
	if err := e.m.RevokeLease(t.Context(), "", l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Revoke(t.Context(), "", "job"); err != nil {
		t.Fatal(err)
	}
	want := []string{"hook", "workload.lease.revoke", "hook", "workload.revoke"}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %v", calls)
	}
}

// A caller that leaves mid call does not lose the record.
func TestAuditIgnoresCancel(t *testing.T) {
	t.Parallel()
	var calls []string
	e := newEnv(t, identity.WithAudit(orderSink{&calls}))

	ctx, cancel := context.WithCancel(t.Context())
	e.enrollments.after["insert"] = cancel
	enroll, _, err := e.m.CreateEnrollment(ctx, identity.EnrollmentInput{Claims: claims("", "job")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	e.enrollments.after["consume"] = cancel
	if _, _, err := e.m.Enroll(ctx, enroll, noAddr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	e.leases.before["list"] = cancel
	if _, err := e.m.Revoke(ctx, "", "job"); err != nil {
		t.Fatal(err)
	}
	want := []string{"workload.enrollment.create", "workload.enroll", "workload.revoke"}
	if !slices.Equal(calls, want) || e.m.AuditLosses() != 0 {
		t.Fatalf("calls = %v, losses %d", calls, e.m.AuditLosses())
	}
}

func TestHookPanicKeepsRecord(t *testing.T) {
	t.Parallel()
	var calls []string
	e := newEnv(t, identity.WithAudit(orderSink{&calls}),
		identity.WithOnRevoke(func(context.Context, identity.Revocation) { panic("hook") }))
	e.lease(t, claims("", "job"))
	calls = nil
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		_, _ = e.m.Revoke(t.Context(), "", "job")
	}()
	if !slices.Equal(calls, []string{"workload.revoke"}) {
		t.Fatalf("calls = %v", calls)
	}
}

func TestRecordFromTheFuture(t *testing.T) {
	t.Parallel()
	e := newEnv(t, identity.WithEnrollmentTTL(time.Hour))
	ctx := t.Context()
	// The clock runs a year ahead, then is corrected.
	const year = 365 * 24 * time.Hour
	e.clock.Add(year)
	raw, l := e.lease(t, claims("", "job"))
	enroll, _ := e.enrollment(t, claims("", "job"))
	e.clock.Add(-year)

	_, err := e.m.Authenticate(ctx, raw, noAddr)
	wantRefused(t, err)
	_, err = e.m.Renew(ctx, raw, noAddr)
	wantRefused(t, err)
	_, err = e.m.Validate(ctx, l.ID)
	wantRefused(t, err)
	_, _, err = e.m.Enroll(ctx, enroll, noAddr)
	wantRefused(t, err)
	if e.leaseCount(t, "") != 1 {
		t.Error("List hides a lease that can still be revoked")
	}
	if err := e.m.RevokeLease(ctx, "", l.ID); err != nil {
		t.Fatal(err)
	}

	// Up to a minute of difference is accepted.
	raw, _ = e.lease(t, claims("", "job"))
	e.clock.Add(-time.Minute)
	if _, err := e.m.Authenticate(ctx, raw, noAddr); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(-time.Nanosecond)
	_, err = e.m.Authenticate(ctx, raw, noAddr)
	wantRefused(t, err)
}

// The clock steps back between the check of the token and the update.
func TestRenewRechecksTheClock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	raw, _ := e.lease(t, claims("", "job"))
	e.leases.before["update"] = func() { e.clock.Add(-time.Hour) }
	_, err := e.m.Renew(t.Context(), raw, noAddr)
	wantRefused(t, err)
}

func TestBadClock(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		bad  time.Time
	}{
		{"zero time", time.Time{}},
		{"the Unix epoch", time.Unix(0, 0)},
		{"under a millisecond after the epoch", time.Unix(0, 999_999)},
		{"before the epoch", time.Unix(-1, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			testBadClock(t, tt.bad)
		})
	}
}

// testBadClock checks that every call fails while the clock returns bad.
func testBadClock(t *testing.T, bad time.Time) {
	t.Helper()
	var hook []identity.Revocation
	e := newEnv(t, identity.WithOnRevoke(func(_ context.Context, r identity.Revocation) { hook = append(hook, r) }))
	ctx := t.Context()
	raw, l := e.lease(t, claims("", "job"))
	enroll, _ := e.enrollment(t, claims("", "job"))
	good := e.clock.now
	e.clock.now = bad

	failed := func(err error) {
		t.Helper()
		if err == nil || errors.Is(err, identity.ErrInvalid) || !strings.Contains(err.Error(), "Unix epoch") {
			t.Errorf("error = %v, want a clock failure", err)
		}
	}
	_, err := e.m.Revoke(ctx, "", "job")
	failed(err)
	failed(e.m.RevokeLease(ctx, "", l.ID))
	if len(hook) != 2 || hook[0].Err == nil || hook[1].Err == nil {
		t.Errorf("hook = %+v", hook)
	}
	_, _, err = e.m.CreateEnrollment(ctx, identity.EnrollmentInput{Claims: claims("", "job")})
	failed(err)
	_, _, err = e.m.Enroll(ctx, enroll, noAddr)
	failed(err)
	_, err = e.m.Authenticate(ctx, raw, noAddr)
	failed(err)
	_, err = e.m.Renew(ctx, raw, noAddr)
	failed(err)
	_, err = e.m.Validate(ctx, l.ID)
	failed(err)
	_, err = e.m.List(ctx, "", "")
	failed(err)

	e.clock.now = good
	e.leases.before["update"] = func() { e.clock.now = bad }
	_, err = e.m.Renew(ctx, raw, noAddr)
	failed(err)
	e.clock.now = good
	// Nothing was revoked or used up.
	if _, err := e.m.Authenticate(ctx, raw, noAddr); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.m.Enroll(ctx, enroll, noAddr); err != nil {
		t.Fatal(err)
	}
}

// Why a store must not be shared between trust domains.
func TestSharedStoreHasNoAudience(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := token.NewMemoryStore[identity.Claims]()
	manager := func(prefix string) *identity.Manager {
		m, err := identity.New(store, store, identity.WithTokenPrefix(prefix))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	a, b := manager("appa"), manager("appb")
	enroll, _, err := a.CreateEnrollment(ctx, identity.EnrollmentInput{Claims: claims("", "job")})
	if err != nil {
		t.Fatal(err)
	}
	raw, l, err := a.Enroll(ctx, enroll, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Authenticate(ctx, raw, noAddr)
	wantRefused(t, err)
	if _, err := manager("appa").Authenticate(ctx, raw, noAddr); err != nil {
		t.Errorf("same prefix: %v", err)
	}
	if _, err := b.Validate(ctx, l.ID); err != nil {
		t.Errorf("Validate: %v", err)
	}
	if ls, err := b.List(ctx, "", ""); err != nil || len(ls) != 1 {
		t.Errorf("List: %v %v", ls, err)
	}
	if _, err := b.Revoke(ctx, "", "job"); err != nil {
		t.Fatal(err)
	}
	_, err = a.Authenticate(ctx, raw, noAddr)
	wantRefused(t, err)
}

// quotingStore fails its lookups with the ID in the message.
type quotingStore struct{ *hooked }

func (s quotingStore) Get(_ context.Context, id string) (token.Record[identity.Claims], error) {
	return token.Record[identity.Claims]{}, fmt.Errorf("query %s: %w", id, errStore)
}

func TestLookupErrorLeavesOutTheID(t *testing.T) {
	t.Parallel()
	m, err := identity.New(newStore(), quotingStore{newStore()})
	if err != nil {
		t.Fatal(err)
	}
	const mistake = "wl_lease_passed_by_mistake"
	_, validateErr := m.Validate(t.Context(), mistake)
	for _, err := range []error{m.RevokeLease(t.Context(), "", mistake), validateErr} {
		wantErr(t, err, errStore)
		if strings.Contains(err.Error(), mistake) || errors.Unwrap(err) != nil {
			t.Errorf("error repeats the argument: %v", err)
		}
	}
}

// fullClaims returns claims of exactly identity.MaxClaimsSize bytes.
func fullClaims(t *testing.T) identity.Claims {
	t.Helper()
	c := identity.Claims{WorkloadID: "w", Parent: strings.Repeat("p", identity.MaxIDLen), Attributes: map[string]string{}}
	size := func() int {
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		return len(data)
	}
	for i := 0; size() < identity.MaxClaimsSize-200; i++ {
		c.Attributes[fmt.Sprintf("%0100d", i)] = ""
	}
	c.Attributes["z"] = ""
	c.Attributes["z"] = strings.Repeat("v", identity.MaxClaimsSize-size())
	if size() != identity.MaxClaimsSize {
		t.Fatalf("size = %d", size())
	}
	return c
}

func TestClaimsAndCIDRLimits(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := fullClaims(t)
	cidrs := make([]netip.Prefix, identity.MaxCIDRs+1)
	for i := range cidrs {
		cidrs[i] = netip.MustParsePrefix(fmt.Sprintf("2001:db8:ffff:ffff:ffff:ffff:ffff:%x/128", 0xff00+i))
	}
	_, _, err := e.m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: c, CIDRs: cidrs})
	wantErr(t, err, token.ErrInvalidCIDR)

	c.Attributes["z"] += "v"
	_, _, err = e.m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: c})
	wantErr(t, err, identity.ErrInvalidClaims)
}

// The record says what was granted, without the values, and the largest
// enrollment still fits the recorder's default limit.
func TestAuditOfGrant(t *testing.T) {
	t.Parallel()
	sink := &audit.MemorySink{}
	e := newEnv(t, identity.WithAudit(audit.New(sink)))
	create := func(c identity.Claims, cidrs []netip.Prefix) map[string]any {
		t.Helper()
		_, _, err := e.m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: c, CIDRs: cidrs})
		if err != nil {
			t.Fatal(err)
		}
		events := sink.Events()
		return events[len(events)-1].Details
	}

	c := identity.Claims{
		WorkloadID: "job", Tenant: "t", Parent: "runner-1",
		Attributes: map[string]string{"role": "admin-value", "image": "private-value"},
	}
	d := create(c, []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")})
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	all, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"parent":"runner-1"`, `"cidrs":["192.0.2.0/24"]`, `"attribute_keys":["image","role"]`,
		`"claims_digest":"sha256:` + hex.EncodeToString(sum[:]) + `"`,
	} {
		if !strings.Contains(string(all), want) {
			t.Errorf("details %s lack %s", all, want)
		}
	}
	if strings.Contains(string(all), "-value") {
		t.Errorf("details %s hold a value", all)
	}

	cidrs := make([]netip.Prefix, identity.MaxCIDRs)
	for i := range cidrs {
		cidrs[i] = netip.MustParsePrefix(fmt.Sprintf("2001:db8:ffff:ffff:ffff:ffff:ffff:%x/128", 0xff00+i))
	}
	big := fullClaims(t)
	big.Tenant = ""
	if d := create(big, cidrs); d[audit.TruncatedKey] != nil || d["claims_digest"] == nil {
		t.Errorf("details were dropped: %v", d)
	}
}
