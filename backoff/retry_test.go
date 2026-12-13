package backoff_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

var errFlaky = errors.New("flaky")

func TestMaxRequestedDelay(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opt  backoff.Option
		want time.Duration
	}{
		{"clamped", backoff.WithMaxRequestedDelay(time.Second), time.Second},
		{"below bound", backoff.WithMaxRequestedDelay(2 * time.Hour), time.Hour},
		{"unbounded by default", backoff.WithMaxRequestedDelay(0), time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var tm timer
			fn, _ := failing(backoff.RetryAfter(errFlaky, time.Hour))
			if err := backoff.Retry(t.Context(), backoff.Policy{}, fn, tt.opt, backoff.WithAfter(tm.after)); err != nil {
				t.Fatal(err)
			}
			if got := tm.got(); !equalDurations(got, []time.Duration{tt.want}) {
				t.Errorf("waits = %v, want [%v]", got, tt.want)
			}
		})
	}
}

func TestRequestedDelayBeyondDeadline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var tm timer
	fn, calls := failing(backoff.RetryAfter(errFlaky, time.Hour), nil)
	err := backoff.Retry(ctx, backoff.Policy{}, fn, backoff.WithAfter(tm.after))
	if !errors.Is(err, backoff.ErrWaitExceedsDeadline) || !errors.Is(err, errFlaky) {
		t.Fatalf("err = %v, want ErrWaitExceedsDeadline wrapping the last error", err)
	}
	if calls() != 1 || len(tm.got()) != 0 {
		t.Errorf("calls = %d, waits = %v; want one call and no wait", calls(), tm.got())
	}

	// A clamp below the time left lets the retry proceed.
	fn, _ = failing(backoff.RetryAfter(errFlaky, time.Hour))
	err = backoff.Retry(ctx, backoff.Policy{}, fn, backoff.WithAfter(tm.after), backoff.WithMaxRequestedDelay(time.Second))
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

// pastDeadline is a context whose deadline has passed while Err still
// reports nothing: the window in which a zero requested delay must not be
// taken for one that is too long. It never ends otherwise.
type pastDeadline struct{}

func (pastDeadline) Deadline() (time.Time, bool) { return time.Unix(0, 0), true }
func (pastDeadline) Done() <-chan struct{}       { return nil }
func (pastDeadline) Err() error                  { return nil }
func (pastDeadline) Value(key any) any           { return nil }

func TestZeroRequestedDelayPastDeadline(t *testing.T) {
	t.Parallel()
	fn, calls := failing(backoff.RetryAfter(errFlaky, 0), nil)
	err := backoff.Retry(pastDeadline{}, backoff.Policy{}, fn)
	if err != nil {
		t.Fatalf("err = %v, want nil: a zero wait needs no time before the deadline", err)
	}
	if calls() != 2 {
		t.Errorf("calls = %d, want 2", calls())
	}
}

func TestSingleAttemptMessage(t *testing.T) {
	t.Parallel()
	fn, _ := failing(errFlaky, errFlaky)
	err := backoff.Retry(t.Context(), backoff.Policy{}, fn, backoff.WithMaxAttempts(1))
	if want := "backoff: attempts exhausted after 1 attempt: flaky"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// timer records the waits Retry asks for and lets each one pass at once.
type timer struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (tm *timer) after(d time.Duration) <-chan time.Time {
	tm.mu.Lock()
	tm.waits = append(tm.waits, d)
	tm.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

func (tm *timer) got() []time.Duration {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return append([]time.Duration(nil), tm.waits...)
}

// failing returns a function that fails with errs in turn and then
// succeeds, and a counter of its calls.
func failing(errs ...error) (fn func(context.Context) error, calls func() int) {
	n := 0
	return func(context.Context) error {
			n++
			if n <= len(errs) {
				return errs[n-1]
			}
			return nil
		}, func() int {
			return n
		}
}

func equalDurations(a, b []time.Duration) bool { return slices.Equal(a, b) }

func TestRetry(t *testing.T) {
	t.Parallel()
	errBad := errors.New("bad request")
	wrapped1 := wrap(backoff.Permanent(errBad))
	tests := []struct {
		name      string
		policy    backoff.Policy
		errs      []error
		opts      []backoff.Option
		wantCalls int
		wantWaits []time.Duration
		wantIs    []error
		wantNil   bool
		wantExact error
	}{
		{
			name: "first call succeeds", wantCalls: 1, wantNil: true,
		},
		{
			name: "succeeds after failures", errs: []error{errFlaky, errFlaky, errFlaky},
			wantCalls: 4, wantNil: true,
			wantWaits: []time.Duration{time.Second, 2 * time.Second, 4 * time.Second},
		},
		{
			name: "exhausted", errs: []error{errFlaky, errFlaky, errFlaky, errFlaky},
			opts:      []backoff.Option{backoff.WithMaxAttempts(3)},
			wantCalls: 3, wantIs: []error{backoff.ErrExhausted, errFlaky},
			wantWaits: []time.Duration{time.Second, 2 * time.Second},
		},
		{
			name: "default max attempts", errs: make20(errFlaky),
			wantCalls: backoff.DefaultMaxAttempts, wantIs: []error{backoff.ErrExhausted, errFlaky},
			wantWaits: []time.Duration{
				time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
				32 * time.Second, 64 * time.Second, 128 * time.Second, 256 * time.Second,
			},
		},
		{
			name: "no attempt limit", errs: make20(errFlaky),
			policy:    backoff.Policy{Base: time.Millisecond, Max: time.Millisecond},
			opts:      []backoff.Option{backoff.WithMaxAttempts(0)},
			wantCalls: 21, wantNil: true,
		},
		{
			name: "permanent stops at once", errs: []error{errFlaky, backoff.Permanent(errBad)},
			wantCalls: 2, wantExact: errBad, wantWaits: []time.Duration{time.Second},
		},
		{
			name: "wrapped permanent", errs: []error{wrapped1},
			wantCalls: 1, wantExact: wrapped1,
		},
		{
			name:      "retry after overrides policy and cap",
			errs:      []error{backoff.RetryAfter(errFlaky, time.Hour), errFlaky},
			policy:    backoff.Policy{Max: time.Minute},
			wantCalls: 3, wantNil: true,
			wantWaits: []time.Duration{time.Hour, 2 * time.Second},
		},
		{
			name:      "retry after zero does not wait",
			errs:      []error{backoff.RetryAfter(errFlaky, 0), backoff.RetryAfter(errFlaky, -time.Second)},
			wantCalls: 3, wantNil: true,
		},
		{
			name: "jitter from WithRand", errs: []error{errFlaky, errFlaky},
			policy:    backoff.Policy{Jitter: 0.5},
			opts:      []backoff.Option{backoff.WithRand(fixed(0.5))},
			wantCalls: 3, wantNil: true,
			wantWaits: []time.Duration{750 * time.Millisecond, 1500 * time.Millisecond},
		},
		{
			name: "invalid policy", policy: backoff.Policy{Jitter: 2},
			wantCalls: 0, wantIs: []error{backoff.ErrInvalidPolicy},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tm := &timer{}
			fn, calls := failing(tt.errs...)
			opts := append([]backoff.Option{backoff.WithAfter(tm.after)}, tt.opts...)
			err := backoff.Retry(t.Context(), tt.policy, fn, opts...)

			switch {
			case tt.wantNil && err != nil:
				t.Fatalf("Retry() = %v, want nil", err)
			case tt.wantExact != nil && err != tt.wantExact: //nolint:errorlint // the unwrapped error itself is the contract
				t.Fatalf("Retry() = %#v, want exactly %#v", err, tt.wantExact)
			}
			for _, target := range tt.wantIs {
				if !errors.Is(err, target) {
					t.Errorf("Retry() = %v, want it to match %v", err, target)
				}
			}
			if calls() != tt.wantCalls {
				t.Errorf("calls = %d, want %d", calls(), tt.wantCalls)
			}
			if got := tm.got(); tt.wantWaits != nil && !equalDurations(got, tt.wantWaits) {
				t.Errorf("waits = %v, want %v", got, tt.wantWaits)
			}
		})
	}
}

func make20(err error) []error {
	errs := make([]error, 20)
	for i := range errs {
		errs[i] = err
	}
	return errs
}

func wrap(err error) error { return &wrapped{err} }

type wrapped struct{ err error }

func (w *wrapped) Error() string { return "wrapped: " + w.err.Error() }
func (w *wrapped) Unwrap() error { return w.err }

func TestRetryOnRetry(t *testing.T) {
	t.Parallel()
	type call struct {
		attempt int
		err     error
		wait    time.Duration
	}
	var got []call
	fn, _ := failing(errFlaky, errFlaky)
	err := backoff.Retry(t.Context(), backoff.Policy{}, fn,
		backoff.WithAfter((&timer{}).after),
		backoff.WithOnRetry(func(attempt int, err error, wait time.Duration) {
			got = append(got, call{attempt, err, wait})
		}))
	if err != nil {
		t.Fatal(err)
	}
	want := []call{{1, errFlaky, time.Second}, {2, errFlaky, 2 * time.Second}}
	if len(got) != len(want) {
		t.Fatalf("OnRetry calls = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("OnRetry call %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestRetryCanceledBeforeFirstAttempt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fn, calls := failing()
	err := backoff.Retry(ctx, backoff.Policy{}, fn)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Retry() = %v, want context.Canceled", err)
	}
	if calls() != 0 {
		t.Errorf("calls = %d, want 0", calls())
	}
}

func TestRetryCanceledDuringWait(t *testing.T) {
	t.Parallel()
	errStop := errors.New("shutting down")
	for _, tc := range []struct {
		name  string
		after func(time.Duration) <-chan time.Time
	}{
		{"real timer", nil},
		{"custom timer", func(time.Duration) <-chan time.Time { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancelCause(t.Context())
			fn, calls := failing(errFlaky, errFlaky)
			err := backoff.Retry(ctx, backoff.Policy{Base: time.Hour, Max: time.Hour}, fn,
				backoff.WithAfter(tc.after),
				backoff.WithOnRetry(func(int, error, time.Duration) { cancel(errStop) }))
			if !errors.Is(err, errStop) || !errors.Is(err, errFlaky) {
				t.Errorf("Retry() = %v, want it to match the cause and the last error", err)
			}
			if calls() != 1 {
				t.Errorf("calls = %d, want 1", calls())
			}
		})
	}
}

func TestRetryFailsAfterContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	err := backoff.Retry(ctx, backoff.Policy{}, func(ctx context.Context) error {
		calls++
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Retry() = %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestRetryRealTimer(t *testing.T) {
	t.Parallel()
	fn, calls := failing(errFlaky)
	p := backoff.Policy{Base: time.Microsecond, Max: time.Microsecond}
	if err := backoff.Retry(t.Context(), p, fn); err != nil {
		t.Fatal(err)
	}
	if calls() != 2 {
		t.Errorf("calls = %d, want 2", calls())
	}
}

func TestRetryNilFunctionPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("Retry(nil) did not panic")
		}
	}()
	_ = backoff.Retry(t.Context(), backoff.Policy{}, nil)
}

func TestRetryConcurrent(t *testing.T) {
	t.Parallel()
	p := backoff.Policy{Base: time.Millisecond, Max: time.Millisecond, Jitter: 0.5}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			fn, _ := failing(errFlaky, errFlaky)
			if err := backoff.Retry(t.Context(), p, fn, backoff.WithAfter((&timer{}).after)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestPermanent(t *testing.T) {
	t.Parallel()
	if backoff.Permanent(nil) != nil {
		t.Error("Permanent(nil) != nil")
	}
	err := backoff.Permanent(errFlaky)
	if !backoff.IsPermanent(err) || !backoff.IsPermanent(wrap(err)) {
		t.Error("IsPermanent of a marked error = false")
	}
	if backoff.IsPermanent(errFlaky) || backoff.IsPermanent(nil) {
		t.Error("IsPermanent of an unmarked error = true")
	}
	if !errors.Is(err, errFlaky) || err.Error() != errFlaky.Error() {
		t.Errorf("Permanent(err) = %v, want it to match and read as err", err)
	}
}

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	if backoff.RetryAfter(nil, time.Second) != nil {
		t.Error("RetryAfter(nil) != nil")
	}
	err := backoff.RetryAfter(errFlaky, 3*time.Second)
	if d, ok := backoff.RequestedDelay(wrap(err)); !ok || d != 3*time.Second {
		t.Errorf("RequestedDelay = %v, %v; want 3s, true", d, ok)
	}
	if d, ok := backoff.RequestedDelay(backoff.RetryAfter(errFlaky, -time.Second)); !ok || d != 0 {
		t.Errorf("RequestedDelay of a negative delay = %v, %v; want 0, true", d, ok)
	}
	if _, ok := backoff.RequestedDelay(errFlaky); ok {
		t.Error("RequestedDelay of an unmarked error reports a delay")
	}
	if !errors.Is(err, errFlaky) || err.Error() != errFlaky.Error() {
		t.Errorf("RetryAfter(err) = %v, want it to match and read as err", err)
	}
	if backoff.IsPermanent(err) {
		t.Error("RetryAfter error is permanent")
	}
}
