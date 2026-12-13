// Package ratelimittest checks implementations of
// [ratelimit.BackoffStore]. Run [TestBackoffStore] from a test in the
// package that implements the store:
//
//	func TestStore(t *testing.T) {
//		ratelimittest.TestBackoffStore(t, func(t *testing.T) ratelimit.BackoffStore {
//			return newTestStore(t) // an empty store, cleaned up by t.Cleanup
//		})
//	}
package ratelimittest

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// TestBackoffStore runs the [ratelimit.BackoffStore] contract against the
// stores newStore returns: missing keys, every rule of
// [ratelimit.BackoffUpdate.Apply], key isolation (including empty, long
// and non-ASCII keys), reset, concurrent updates of one key that must not
// lose a change, and a [ratelimit.Backoff] on top of the store, including
// parallel attempts. newStore is called once per subtest and must return
// an empty store.
//
// Subtests do not call t.Parallel, so stores that cannot be shared between
// tests need no extra care. Times are compared to the millisecond.
func TestBackoffStore(t *testing.T, newStore func(t *testing.T) ratelimit.BackoffStore) {
	t.Helper()
	for _, tc := range cases() {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(caseT{t}, newStore(t))
		})
	}
}

type storeCase struct {
	name string
	run  func(t caseT, s ratelimit.BackoffStore)
}

// caseT is the *testing.T of a case body. Case bodies are tests in their
// own right, not helpers, so failures report their own lines.
type caseT struct{ *testing.T }

// base is a fixed time in a non-UTC zone; stores may return it in any zone.
func base() time.Time {
	return time.Date(2026, time.March, 14, 15, 9, 26, 535_000_000, time.FixedZone("UTC+2", 2*60*60))
}

// upd returns an update at base plus d whose cutoff keeps every state
// written from base on.
func upd(d time.Duration, failures, pending int) ratelimit.BackoffUpdate {
	return ratelimit.BackoffUpdate{
		Now:          base().Add(d),
		ForgetBefore: base().Add(-time.Hour),
		Failures:     failures,
		Pending:      pending,
	}
}

func cases() []storeCase {
	return []storeCase{
		{"missing key", testMissing},
		{"update rules", testRules},
		{"decay", testDecay},
		{"key isolation", testIsolation},
		{"reset", testReset},
		{"concurrent updates", testConcurrent},
		{"backoff schedule", testBackoff},
		{"parallel attempts", testParallelAttempts},
	}
}

func testMissing(t caseT, s ratelimit.BackoffStore) {
	got, ok, err := s.Get(t.Context(), "missing")
	if err != nil || ok || got != (ratelimit.BackoffState{}) {
		t.Fatalf("Get(missing) = %+v, %v, %v; want zero state, false, nil", got, ok, err)
	}
	if err := s.Reset(t.Context(), "missing"); err != nil {
		t.Fatalf("Reset(missing) = %v; want nil", err)
	}
}

// testRules applies a sequence of updates to one key and checks each
// result against BackoffUpdate.Apply, both as returned and as stored.
func testRules(t caseT, s ratelimit.BackoffStore) {
	steps := []struct {
		name string
		u    ratelimit.BackoffUpdate
	}{
		{"first failure creates the state", upd(0, 1, 0)},
		{"attempt", upd(time.Second, 0, 1)},
		{"second attempt", upd(2*time.Second, 0, 1)},
		{"attempt resolved as failure", upd(3*time.Second, 1, -1)},
		{"attempt withdrawn", upd(4*time.Second, 0, -1)},
		{"withdraw below zero", upd(5*time.Second, 0, -1)},
		{"earlier time", upd(-time.Second, 1, 1)},
		{"large count", upd(6*time.Second, 1<<30, 0)},
	}
	var want ratelimit.BackoffState
	found := false
	for _, st := range steps {
		want = st.u.Apply(want, found)
		found = true
		got, err := s.Update(t.Context(), "key", st.u)
		if err != nil {
			t.Fatalf("%s: Update = %v", st.name, err)
		}
		if !same(got, want) {
			t.Fatalf("%s: Update = %+v; want %+v", st.name, got, want)
		}
		mustGet(t.T, s, "key", want)
	}
}

func testDecay(t caseT, s ratelimit.BackoffStore) {
	mustUpdate(t.T, s, "key", upd(0, 3, 1))
	// A cutoff just before the last change keeps the state.
	keep := ratelimit.BackoffUpdate{Now: base().Add(time.Hour), ForgetBefore: base().Add(-time.Millisecond), Failures: 1}
	if got := mustUpdate(t.T, s, "key", keep); got.Failures != 4 || got.Pending != 1 {
		t.Fatalf("Update before the cutoff = %+v; want 4 failures, 1 pending", got)
	}
	// A cutoff at or after both times forgets it first.
	forget := ratelimit.BackoffUpdate{Now: base().Add(2 * time.Hour), ForgetBefore: base().Add(time.Hour), Pending: 1}
	want := forget.Apply(ratelimit.BackoffState{}, false)
	if got := mustUpdate(t.T, s, "key", forget); !same(got, want) {
		t.Fatalf("Update after the cutoff = %+v; want a fresh state %+v", got, want)
	}
}

func testIsolation(t caseT, s ratelimit.BackoffStore) {
	keys := []string{
		"", "a", "A", "a ", "ip:192.0.2.1", "ip:192.0.2.10",
		"ip:2001:db8::/64", "user:élève", "user:用户",
		"quote'\"; --", strings.Repeat("k", 255),
	}
	for i, k := range keys {
		mustUpdate(t.T, s, k, upd(0, i+1, 0))
	}
	for i, k := range keys {
		mustGet(t.T, s, k, upd(0, i+1, 0).Apply(ratelimit.BackoffState{}, false))
	}
}

func testReset(t caseT, s ratelimit.BackoffStore) {
	mustUpdate(t.T, s, "gone", upd(0, 2, 1))
	kept := mustUpdate(t.T, s, "kept", upd(0, 2, 1))
	if err := s.Reset(t.Context(), "gone"); err != nil {
		t.Fatalf("Reset(gone) = %v", err)
	}
	if got, ok, err := s.Get(t.Context(), "gone"); err != nil || ok {
		t.Fatalf("Get after Reset = %+v, %v, %v; want not found", got, ok, err)
	}
	mustGet(t.T, s, "kept", kept)
	if err := s.Reset(t.Context(), "gone"); err != nil {
		t.Fatalf("second Reset = %v; want nil", err)
	}
	if got := mustUpdate(t.T, s, "gone", upd(0, 1, 0)); got.Failures != 1 {
		t.Fatalf("Update after Reset = %+v; want a fresh count", got)
	}
}

// testConcurrent updates one key from many goroutines at once: failures,
// and attempts that are started and withdrawn. No change may be lost.
func testConcurrent(t caseT, s ratelimit.BackoffStore) {
	const workers, rounds = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, 3*workers*rounds)
	for w := range workers {
		wg.Go(func() {
			for i := range rounds {
				d := time.Duration(w*rounds+i) * time.Millisecond
				for _, u := range []ratelimit.BackoffUpdate{upd(d, 0, 1), upd(d, 1, 0), upd(d, 0, -1)} {
					if _, err := s.Update(t.Context(), "shared", u); err != nil {
						errs <- err
					}
				}
				if _, _, err := s.Get(t.Context(), "shared"); err != nil {
					errs <- err
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	if err := errors.Join(collect(errs)...); err != nil {
		t.Fatalf("concurrent Update: %v", err)
	}
	got, ok, err := s.Get(t.Context(), "shared")
	if err != nil || !ok || got.Failures != workers*rounds || got.Pending != 0 ||
		got.Started != workers*rounds {
		t.Fatalf("after concurrent updates: %+v, %v, %v; want %d failures, %d started and none pending (lost updates?)",
			got, ok, err, workers*rounds, workers*rounds)
	}
	last := base().Add(time.Duration(workers*rounds-1) * time.Millisecond)
	if !truncEqual(got.LastFailure, last) || !truncEqual(got.LastAttempt, last) {
		t.Fatalf("after concurrent updates: times %v, %v; want the latest, %v", got.LastFailure, got.LastAttempt, last)
	}
}

func testBackoff(t caseT, s ratelimit.BackoffStore) {
	now := base()
	b := ratelimit.NewBackoff(s, ratelimit.WithClock(func() time.Time { return now }))
	ctx := t.Context()
	for range ratelimit.DefaultFree + 1 {
		if err := b.Fail(ctx, "account", "ip"); err != nil {
			t.Fatalf("Fail = %v", err)
		}
	}
	blocked, wait, err := b.Blocked(ctx, "account")
	if err != nil || !blocked || wait != ratelimit.DefaultBaseDelay {
		t.Fatalf("Blocked after %d failures = %v, %v, %v; want true, %v, nil",
			ratelimit.DefaultFree+1, blocked, wait, err, ratelimit.DefaultBaseDelay)
	}
	now = now.Add(ratelimit.DefaultBaseDelay)
	a, err := b.Attempt(ctx, "account", "ip")
	if err != nil || !a.Allowed {
		t.Fatalf("Attempt after the delay = %+v, %v; want allowed", a, err)
	}
	if err := a.Succeed(ctx, "account"); err != nil {
		t.Fatalf("Succeed = %v", err)
	}
	if blocked, _, err := b.Blocked(ctx, "account"); err != nil || blocked {
		t.Fatalf("Blocked(account) after Succeed = %v, %v; want false, nil", blocked, err)
	}
	if st, _, err := s.Get(ctx, "ip"); err != nil || st.Failures != ratelimit.DefaultFree+1 || st.Pending != 0 {
		t.Fatalf("ip after Succeed = %+v, %v; want %d failures, none pending", st, err, ratelimit.DefaultFree+1)
	}
}

// testParallelAttempts starts many attempts at one instant on a fresh key
// and resolves them only afterwards: no more may be allowed than the free
// failures plus one.
func testParallelAttempts(t caseT, s ratelimit.BackoffStore) {
	now := base()
	b := ratelimit.NewBackoff(s, ratelimit.WithClock(func() time.Time { return now }))
	const n = 20
	attempts := make([]*ratelimit.BackoffAttempt, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			a, err := b.Attempt(t.Context(), "ip")
			attempts[i] = a
			if err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	if err := errors.Join(collect(errs)...); err != nil {
		t.Fatalf("parallel Attempt: %v", err)
	}
	allowed := 0
	for _, a := range attempts {
		if a.Allowed {
			allowed++
		}
		if err := a.Fail(t.Context()); err != nil {
			t.Fatalf("Fail = %v", err)
		}
	}
	if allowed > ratelimit.DefaultFree+1 {
		t.Fatalf("%d of %d parallel attempts allowed; want at most %d", allowed, n, ratelimit.DefaultFree+1)
	}
	if st, _, err := s.Get(t.Context(), "ip"); err != nil || st.Failures != allowed || st.Pending != 0 {
		t.Fatalf("state after resolving = %+v, %v; want %d failures, none pending", st, err, allowed)
	}
}

func mustUpdate(t *testing.T, s ratelimit.BackoffStore, key string, u ratelimit.BackoffUpdate) ratelimit.BackoffState {
	t.Helper()
	st, err := s.Update(t.Context(), key, u)
	if err != nil {
		t.Fatalf("Update(%q) = %v", key, err)
	}
	return st
}

func mustGet(t *testing.T, s ratelimit.BackoffStore, key string, want ratelimit.BackoffState) {
	t.Helper()
	got, ok, err := s.Get(t.Context(), key)
	if err != nil || !ok {
		t.Fatalf("Get(%q) = %+v, %v, %v; want found", key, got, ok, err)
	}
	if !same(got, want) {
		t.Fatalf("Get(%q) = %+v; want %+v", key, got, want)
	}
}

// same compares states, times to the millisecond and in any zone.
func same(a, b ratelimit.BackoffState) bool {
	return a.Failures == b.Failures && a.Pending == b.Pending && a.Started == b.Started &&
		truncEqual(a.LastFailure, b.LastFailure) && truncEqual(a.LastAttempt, b.LastAttempt)
}

func truncEqual(a, b time.Time) bool {
	return a.Truncate(time.Millisecond).Equal(b.Truncate(time.Millisecond))
}

func collect(ch <-chan error) []error {
	var out []error
	for err := range ch {
		out = append(out, err)
	}
	return out
}
