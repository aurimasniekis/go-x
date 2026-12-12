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
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

// TestBackoffStore runs the [ratelimit.BackoffStore] contract against the
// stores newStore returns: missing keys, round trips, overwrites, key
// isolation (including empty, long and non-ASCII keys), deletion,
// concurrent use and a [ratelimit.Backoff] schedule on top of the store.
// newStore is called once per subtest and must return an empty store.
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

func cases() []storeCase {
	return []storeCase{
		{"missing key", testMissing},
		{"round trip", testRoundTrip},
		{"overwrite", testOverwrite},
		{"key isolation", testIsolation},
		{"delete", testDelete},
		{"concurrent use", testConcurrent},
		{"backoff schedule", testBackoff},
	}
}

func testMissing(t caseT, s ratelimit.BackoffStore) {
	got, ok, err := s.Get(t.Context(), "missing")
	if err != nil || ok || got != (ratelimit.BackoffState{}) {
		t.Fatalf("Get(missing) = %+v, %v, %v; want zero state, false, nil", got, ok, err)
	}
	if err := s.Delete(t.Context(), "missing"); err != nil {
		t.Fatalf("Delete(missing) = %v; want nil", err)
	}
}

func testRoundTrip(t caseT, s ratelimit.BackoffStore) {
	for _, want := range []ratelimit.BackoffState{
		{Failures: 1, LastFailure: base()},
		{Failures: 1 << 30, LastFailure: base().Add(time.Hour)},
	} {
		mustPut(t.T, s, "key", want)
		mustGet(t.T, s, "key", want)
	}
}

func testOverwrite(t caseT, s ratelimit.BackoffStore) {
	mustPut(t.T, s, "key", ratelimit.BackoffState{Failures: 5, LastFailure: base()})
	want := ratelimit.BackoffState{Failures: 1, LastFailure: base().Add(time.Minute)}
	mustPut(t.T, s, "key", want)
	mustGet(t.T, s, "key", want)
}

func testIsolation(t caseT, s ratelimit.BackoffStore) {
	keys := []string{
		"", "a", "A", "a ", "ip:192.0.2.1", "ip:192.0.2.10",
		"ip:2001:db8::/64", "user:élève", "user:用户",
		"quote'\"; --", strings.Repeat("k", 255),
	}
	for i, k := range keys {
		mustPut(t.T, s, k, ratelimit.BackoffState{Failures: i + 1, LastFailure: base()})
	}
	for i, k := range keys {
		mustGet(t.T, s, k, ratelimit.BackoffState{Failures: i + 1, LastFailure: base()})
	}
}

func testDelete(t caseT, s ratelimit.BackoffStore) {
	st := ratelimit.BackoffState{Failures: 2, LastFailure: base()}
	mustPut(t.T, s, "gone", st)
	mustPut(t.T, s, "kept", st)
	if err := s.Delete(t.Context(), "gone"); err != nil {
		t.Fatalf("Delete(gone) = %v", err)
	}
	if got, ok, err := s.Get(t.Context(), "gone"); err != nil || ok {
		t.Fatalf("Get after Delete = %+v, %v, %v; want not found", got, ok, err)
	}
	mustGet(t.T, s, "kept", st)
	if err := s.Delete(t.Context(), "gone"); err != nil {
		t.Fatalf("second Delete = %v; want nil", err)
	}
}

func testConcurrent(t caseT, s ratelimit.BackoffStore) {
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := range workers {
		wg.Go(func() {
			key := fmt.Sprintf("worker-%d", w)
			for i := range 10 {
				st := ratelimit.BackoffState{Failures: i + 1, LastFailure: base()}
				if err := s.Put(t.Context(), key, st); err != nil {
					errs <- err
					return
				}
				if _, _, err := s.Get(t.Context(), key); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	if err := errors.Join(collect(errs)...); err != nil {
		t.Fatalf("concurrent Put/Get: %v", err)
	}
	for w := range workers {
		mustGet(t.T, s, fmt.Sprintf("worker-%d", w), ratelimit.BackoffState{Failures: 10, LastFailure: base()})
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
	if err := b.Reset(ctx, "account"); err != nil {
		t.Fatalf("Reset = %v", err)
	}
	if blocked, _, err := b.Blocked(ctx, "account"); err != nil || blocked {
		t.Fatalf("Blocked(account) after Reset = %v, %v; want false, nil", blocked, err)
	}
	if blocked, _, err := b.Blocked(ctx, "ip"); err != nil || !blocked {
		t.Fatalf("Blocked(ip) after resetting account = %v, %v; want true, nil", blocked, err)
	}
}

func mustPut(t *testing.T, s ratelimit.BackoffStore, key string, st ratelimit.BackoffState) {
	t.Helper()
	if err := s.Put(t.Context(), key, st); err != nil {
		t.Fatalf("Put(%q) = %v", key, err)
	}
}

func mustGet(t *testing.T, s ratelimit.BackoffStore, key string, want ratelimit.BackoffState) {
	t.Helper()
	got, ok, err := s.Get(t.Context(), key)
	if err != nil || !ok {
		t.Fatalf("Get(%q) = %+v, %v, %v; want found", key, got, ok, err)
	}
	if got.Failures != want.Failures || !got.LastFailure.Truncate(time.Millisecond).Equal(want.LastFailure.Truncate(time.Millisecond)) {
		t.Fatalf("Get(%q) = %+v; want %+v", key, got, want)
	}
}

func collect(ch <-chan error) []error {
	var out []error
	for err := range ch {
		out = append(out, err)
	}
	return out
}
