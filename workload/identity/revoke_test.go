package identity_test

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/workload/identity"
)

func TestRevokeEndsTheWorkload(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	raw1, l1 := e.lease(t, claims("t1", "job"))
	raw2, l2 := e.lease(t, claims("t1", "job"))
	unused, en := e.enrollment(t, claims("t1", "job"))
	otherTenant, _ := e.lease(t, claims("t2", "job"))
	otherWorkload, _ := e.lease(t, claims("t1", "job2"))
	spare, _ := e.enrollment(t, claims("t2", "job"))
	// A tenant and ID that would collide with "t1" and "job" if joined naively.
	slash, _ := e.lease(t, claims("t1/job", "x"))

	got, err := e.m.Revoke(ctx, "t1", "job")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{l1.ID, l2.ID}
	slices.Sort(want)
	slices.Sort(got.LeaseIDs)
	if got.Tenant != "t1" || got.WorkloadID != "job" || !slices.Equal(got.LeaseIDs, want) ||
		!slices.Equal(got.EnrollmentIDs, []string{en.ID}) {
		t.Fatalf("revocation = %+v", got)
	}
	for _, raw := range []string{raw1, raw2} {
		_, err := e.m.Authenticate(ctx, raw, noAddr)
		wantRefused(t, err)
		_, err = e.m.Renew(ctx, raw, noAddr)
		wantRefused(t, err)
	}
	_, _, err = e.m.Enroll(ctx, unused, noAddr)
	wantRefused(t, err)
	for _, raw := range []string{otherTenant, otherWorkload, slash} {
		if _, err := e.m.Authenticate(ctx, raw, noAddr); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := e.m.Enroll(ctx, spare, noAddr); err != nil {
		t.Fatal(err)
	}
	// Nor does revoking the pair that a naive join would confuse with it.
	if _, err := e.m.Revoke(ctx, "t1", "job/x"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Authenticate(ctx, slash, noAddr); err != nil {
		t.Fatalf("t1/job, x: %v", err)
	}
	// The workload can be enrolled again.
	again, _ := e.lease(t, claims("t1", "job"))
	if _, err := e.m.Authenticate(ctx, again, noAddr); err != nil {
		t.Fatal(err)
	}
	// A store that ignores the filter does not widen a revocation.
	e.leases.ignoreFilter, e.enrollments.ignoreFilter = true, true
	if _, err := e.m.Revoke(ctx, "t1", "job"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Authenticate(ctx, otherTenant, noAddr); err != nil {
		t.Fatal(err)
	}
	_, err = e.m.Revoke(ctx, "t1", "")
	wantErr(t, err, identity.ErrInvalidClaims)
}

// Whatever point of Enroll a Revoke lands on, no lease is left working.
func TestRevokeDuringEnroll(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		hooks    func(e *env) map[string]func()
		op       string
		enrolled bool // Enroll finished before the revocation did
	}{
		{"before the lease is stored", func(e *env) map[string]func() { return e.leases.before }, "insert", false},
		{"between storing the lease and using the enrollment", func(e *env) map[string]func() { return e.leases.after }, "insert", false},
		{"after using the enrollment", func(e *env) map[string]func() { return e.enrollments.after }, "consume", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			enroll, _ := e.enrollment(t, claims("", "job"))
			tt.hooks(e)[tt.op] = func() {
				if _, err := e.m.Revoke(t.Context(), "", "job"); err != nil {
					t.Error(err)
				}
			}
			raw, _, err := e.m.Enroll(t.Context(), enroll, noAddr)
			if tt.enrolled {
				if err != nil {
					t.Fatal(err)
				}
				_, err = e.m.Authenticate(t.Context(), raw, noAddr)
			}
			wantRefused(t, err)
			if n := e.leaseCount(t, ""); n != 0 {
				t.Fatalf("%d leases survived", n)
			}
		})
	}
}

// Enroll runs entirely between the moment Revoke lists the enrollments and the
// moment it revokes them: the lease exists by then, so Revoke finds it.
func TestEnrollDuringRevoke(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	enroll, _ := e.enrollment(t, claims("", "job"))
	var raw string
	e.enrollments.before["revoke"] = func() {
		var err error
		if raw, _, err = e.m.Enroll(t.Context(), enroll, noAddr); err != nil {
			t.Error(err)
		}
	}
	got, err := e.m.Revoke(t.Context(), "", "job")
	if err != nil || len(got.LeaseIDs) != 1 || raw == "" {
		t.Fatalf("revocation = %+v, %v", got, err)
	}
	_, err = e.m.Authenticate(t.Context(), raw, noAddr)
	wantRefused(t, err)
}

// A caller that leaves in the middle of Enroll leaves no lease behind: the
// cleanup does not use its context.
func TestEnrollCallerLeaves(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	enroll, _ := e.enrollment(t, claims("", "job"))
	ctx, cancel := context.WithCancel(t.Context())
	e.leases.after["insert"] = cancel
	_, _, err := e.m.Enroll(ctx, enroll, noAddr)
	wantErr(t, err, context.Canceled)
	if n := e.leaseCount(t, ""); n != 0 {
		t.Fatalf("%d leases stayed", n)
	}
}

func TestRevocationHook(t *testing.T) {
	t.Parallel()
	var got []identity.Revocation
	e := newEnv(t, identity.WithOnRevoke(func(ctx context.Context, r identity.Revocation) {
		if ctx.Err() != nil {
			t.Errorf("hook context: %v", ctx.Err())
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("hook context has no deadline")
		}
		got = append(got, r)
	}))
	_, l1 := e.lease(t, claims("t1", "a"))
	_, l2 := e.lease(t, claims("t1", "b"))
	if len(got) != 0 {
		t.Fatalf("hook ran for enrollment: %v", got)
	}
	// The caller leaves in the middle: the revocation still finishes.
	ctx, cancel := context.WithCancel(t.Context())
	e.enrollments.before["list"] = cancel
	if _, err := e.m.Revoke(ctx, "t1", "a"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	e.leases.before["revoke"] = cancel
	if err := e.m.RevokeLease(ctx, "t1", l2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Revoke(t.Context(), "t1", "nobody"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !slices.Equal(got[0].LeaseIDs, []string{l1.ID}) || got[0].WorkloadID != "a" ||
		!slices.Equal(got[1].LeaseIDs, []string{l2.ID}) || got[1].WorkloadID != "b" || got[1].Tenant != "t1" ||
		len(got[2].LeaseIDs) != 0 {
		t.Fatalf("hook = %+v", got)
	}
	// A revocation that never started is not reported.
	_, err := e.m.Revoke(ctx, "t1", "a")
	wantErr(t, err, context.Canceled)
	wantErr(t, e.m.RevokeLease(t.Context(), "t2", l2.ID), identity.ErrNotFound)
	wantErr(t, e.m.RevokeLease(t.Context(), "t1", "tok_unknown"), identity.ErrNotFound)
	if len(got) != 3 {
		t.Fatalf("hook ran again: %+v", got[3:])
	}
	// Revoking a revoked lease is not an error and reports it again.
	if err := e.m.RevokeLease(t.Context(), "t1", l2.ID); err != nil || len(got) != 4 {
		t.Fatalf("again: %v, %d calls", err, len(got))
	}
}

func TestRevokePartialFailure(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	var got []identity.Revocation
	e := newEnv(t, identity.WithAudit(rec), identity.WithOnRevoke(func(_ context.Context, r identity.Revocation) {
		got = append(got, r)
	}))
	raw1, l1 := e.lease(t, claims("", "job"))
	e.clock.Add(1)
	raw2, _ := e.lease(t, claims("", "job"))
	e.leases.fail["revoke "+l1.ID] = errStore
	out, err := e.m.Revoke(t.Context(), "", "job")
	wantErr(t, err, errStore)
	if len(out.LeaseIDs) != 2 || len(got) != 1 || len(got[0].LeaseIDs) != 2 {
		t.Fatalf("reported %+v, hook %+v", out, got)
	}
	if _, err := e.m.Authenticate(t.Context(), raw1, noAddr); err != nil {
		t.Fatalf("the failed one: %v", err)
	}
	_, err = e.m.Authenticate(t.Context(), raw2, noAddr)
	wantRefused(t, err)
	if last := rec.events[len(rec.events)-1]; last.Action != "workload.revoke" || last.Outcome != audit.OutcomeFailure {
		t.Fatalf("event = %+v", last)
	}
}

func TestAuditEvents(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	e := newEnv(t, identity.WithAudit(rec))
	ctx := t.Context()
	enroll, en := e.enrollment(t, claims("t1", "job"))
	raw, l, err := e.m.Enroll(ctx, enroll, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Authenticate(ctx, raw, noAddr); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Renew(ctx, raw, noAddr); err != nil {
		t.Fatal(err)
	}
	if err := e.m.RevokeLease(ctx, "t1", l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Revoke(ctx, "t1", "job"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"workload.enrollment.create", "workload.enroll", "workload.renew", "workload.lease.revoke", "workload.revoke",
	}
	if got := rec.actions(); !slices.Equal(got, want) {
		t.Fatalf("actions = %v", got)
	}
	for i, ev := range rec.events {
		if _, err := audit.New(&audit.MemorySink{}).Prepare(ctx, ev); err != nil {
			t.Errorf("%s: %v", ev.Action, err)
		}
		if ev.Target.ID != "job" || ev.Details["tenant"] != "t1" {
			t.Errorf("event %d = %+v", i, ev)
		}
		for _, v := range ev.Details {
			if s, ok := v.(string); ok && (strings.Contains(s, raw) || strings.Contains(s, enroll)) {
				t.Errorf("%s holds a token", ev.Action)
			}
		}
	}
	if d := rec.events[0].Details; d["enrollment_id"] != en.ID {
		t.Errorf("create = %v", d)
	}
	for _, ev := range rec.events[1:3] {
		if ev.Actor != (audit.Actor{Kind: "workload", ID: "job"}) || ev.Details["lease_id"] != l.ID {
			t.Errorf("%s = %+v", ev.Action, ev)
		}
	}
}

func TestRequiredAudit(t *testing.T) {
	t.Parallel()
	rec := &recorder{err: errSink}
	e := newEnv(t, identity.WithAudit(rec))
	ctx := t.Context()

	raw, _, err := e.m.CreateEnrollment(ctx, identity.EnrollmentInput{Claims: claims("", "job")})
	wantErr(t, err, identity.ErrAudit)
	wantErr(t, err, errSink)
	if ens, _ := e.m.ListEnrollments(ctx, "", ""); len(ens) != 0 || raw != "" {
		t.Fatalf("an unrecorded enrollment works: %v", ens)
	}

	rec.err = nil
	enroll, _ := e.enrollment(t, claims("", "job"))
	rec.err = errSink
	raw, _, err = e.m.Enroll(ctx, enroll, noAddr)
	wantErr(t, err, identity.ErrAudit)
	if n := e.leaseCount(t, ""); n != 0 || raw != "" {
		t.Fatalf("an unrecorded lease works: %d", n)
	}

	rec.err = nil
	raw, l := e.lease(t, claims("", "job"))
	rec.err = errSink
	e.clock.Add(1)
	_, err = e.m.Renew(ctx, raw, noAddr)
	wantErr(t, err, identity.ErrAudit)
	if got, err := e.m.Validate(ctx, l.ID); err != nil || got.ExpiresAt != l.ExpiresAt {
		t.Fatalf("an unrecorded renewal extended: %+v, %v", got, err)
	}
	if e.m.AuditLosses() != 0 {
		t.Fatalf("refusals counted as losses: %d", e.m.AuditLosses())
	}

	// Revocation goes on, and counts the loss.
	if err := e.m.RevokeLease(ctx, "", l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Revoke(ctx, "", "job"); err != nil {
		t.Fatal(err)
	}
	_, err = e.m.Authenticate(ctx, raw, noAddr)
	wantRefused(t, err)
	if e.m.AuditLosses() != 2 {
		t.Fatalf("losses = %d", e.m.AuditLosses())
	}
}

func TestBestEffortAudit(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	rec := &recorder{err: errSink}
	e := newEnv(t, identity.WithAudit(rec), identity.WithLogger(slog.New(slog.NewTextHandler(&log, nil))),
		identity.WithBestEffortAudit(identity.ActionCreateEnrollment, identity.ActionEnroll, identity.ActionRenew))
	raw, l := e.lease(t, claims("", "job"))
	e.clock.Add(1)
	got, err := e.m.Renew(t.Context(), raw, noAddr)
	if err != nil || !got.ExpiresAt.After(l.ExpiresAt) {
		t.Fatalf("renew = %+v, %v", got, err)
	}
	if e.m.AuditLosses() != 3 {
		t.Fatalf("losses = %d", e.m.AuditLosses())
	}
	if !strings.Contains(log.String(), "audit record lost") || strings.Contains(log.String(), raw) {
		t.Fatalf("log = %s", log.String())
	}
	// A best-effort renewal is recorded after it happened, not when refused.
	rec.err = nil
	e.leases.fail["update"] = errStore
	_, err = e.m.Renew(t.Context(), raw, noAddr)
	wantErr(t, err, errStore)
	if a := rec.actions(); len(a) != 0 {
		t.Fatalf("events = %v", a)
	}
}

// One best-effort action leaves the others required.
func TestBestEffortAuditIsPerAction(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	e := newEnv(t, identity.WithAudit(rec), identity.WithBestEffortAudit(identity.ActionRenew))
	enroll, _ := e.enrollment(t, claims("", "job"))
	raw, _ := e.lease(t, claims("", "job"))
	rec.err = errSink
	_, _, err := e.m.Enroll(t.Context(), enroll, noAddr)
	wantErr(t, err, identity.ErrAudit)
	if _, err := e.m.Renew(t.Context(), raw, noAddr); err != nil {
		t.Fatal(err)
	}
}

func TestFailedCleanupIsLogged(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	e := newEnv(t, identity.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	enroll, _ := e.enrollment(t, claims("", "job"))
	e.enrollments.fail["consume"] = errStore
	e.leases.fail["revoke"] = errStore
	raw, _, err := e.m.Enroll(t.Context(), enroll, noAddr)
	wantErr(t, err, errStore)
	if raw != "" || !strings.Contains(log.String(), "cannot revoke an unused record") {
		t.Fatalf("log = %s", log.String())
	}
}
