package backoff_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

// printAfter stands in for time.After in these examples: it prints each
// wait and lets it pass at once. In tests, pass the After method of a fake
// clock instead.
func printAfter(d time.Duration) <-chan time.Time {
	fmt.Println("wait", d)
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

// Retry calls the function until it succeeds, waiting longer after each
// failure.
func ExampleRetry() {
	errUnavailable := errors.New("service unavailable")
	calls := 0
	send := func(context.Context) error {
		calls++
		if calls < 3 {
			return errUnavailable
		}
		fmt.Println("sent on attempt", calls)
		return nil
	}

	p := backoff.Policy{Base: 500 * time.Millisecond, Max: 30 * time.Second}
	err := backoff.Retry(context.Background(), p, send, backoff.WithAfter(printAfter))
	fmt.Println("error:", err)
	// Output:
	// wait 500ms
	// wait 1s
	// sent on attempt 3
	// error: <nil>
}

// A Permanent error stops the retries at once; Retry returns the error
// without the mark.
func ExamplePermanent() {
	errRejected := errors.New("payload rejected")
	err := backoff.Retry(context.Background(), backoff.Policy{}, func(context.Context) error {
		return backoff.Permanent(errRejected)
	})
	fmt.Println(err, errors.Is(err, errRejected))
	// Output: payload rejected true
}

// When every attempt fails, Retry returns ErrExhausted together with the
// last error.
func ExampleWithMaxAttempts() {
	errTimeout := errors.New("timeout")
	err := backoff.Retry(context.Background(), backoff.Policy{}, func(context.Context) error {
		return errTimeout
	}, backoff.WithMaxAttempts(3), backoff.WithAfter(printAfter))
	fmt.Println(err)
	fmt.Println(errors.Is(err, backoff.ErrExhausted), errors.Is(err, errTimeout))
	// Output:
	// wait 1s
	// wait 2s
	// backoff: attempts exhausted after 3 attempts: timeout
	// true true
}

// A server that says when to come back, such as with an HTTP Retry-After
// header, sets the next wait through RetryAfter.
func ExampleRetryAfter() {
	errLimited := errors.New("429 too many requests")
	calls := 0
	err := backoff.Retry(context.Background(), backoff.Policy{}, func(context.Context) error {
		calls++
		if calls == 1 {
			return backoff.RetryAfter(errLimited, 42*time.Second)
		}
		return nil
	}, backoff.WithAfter(printAfter))
	fmt.Println("error:", err)
	// Output:
	// wait 42s
	// error: <nil>
}

// A server can ask for a very long wait. WithMaxRequestedDelay clamps the
// wait that RetryAfter asks for, so here an hour is cut to one second.
func ExampleWithMaxRequestedDelay() {
	calls := 0
	fn := func(context.Context) error {
		calls++
		if calls == 1 {
			// The server asked for an hour: wait at most a second.
			return backoff.RetryAfter(errors.New("rate limited"), time.Hour)
		}
		return nil
	}
	err := backoff.Retry(context.Background(), backoff.Policy{}, fn,
		backoff.WithMaxRequestedDelay(time.Second),
		backoff.WithOnRetry(func(_ int, _ error, wait time.Duration) { fmt.Println("waiting", wait) }),
		backoff.WithAfter(func(time.Duration) <-chan time.Time { return time.After(0) }),
	)
	fmt.Println(err)
	// Output:
	// waiting 1s
	// <nil>
}

// WithOnRetry observes each failure that will be retried, for logs and
// metrics.
func ExampleWithOnRetry() {
	calls := 0
	_ = backoff.Retry(context.Background(), backoff.Policy{Base: time.Second}, func(context.Context) error {
		calls++
		if calls < 3 {
			return errors.New("connection reset")
		}
		return nil
	},
		backoff.WithAfter(func(time.Duration) <-chan time.Time { return printAfter(0) }),
		backoff.WithOnRetry(func(attempt int, err error, wait time.Duration) {
			fmt.Printf("attempt %d failed (%v), retrying in %v\n", attempt, err, wait)
		}),
	)
	// Output:
	// attempt 1 failed (connection reset), retrying in 1s
	// wait 0s
	// attempt 2 failed (connection reset), retrying in 2s
	// wait 0s
}

// Delay gives the schedule for code that stores its next attempt time,
// such as an outbox relay: after n failures, retry at now + Delay(n). The
// zero Policy starts at one second, doubles and stops growing at five
// minutes.
func ExamplePolicy_Delay() {
	var p backoff.Policy
	for _, failures := range []int{1, 2, 3, 8, 9, 20} {
		fmt.Println(failures, p.Delay(failures, nil))
	}
	// Output:
	// 1 1s
	// 2 2s
	// 3 4s
	// 8 2m8s
	// 9 4m16s
	// 20 5m0s
}

// Jitter subtracts a random part of each delay so that many clients do not
// retry in lockstep. With Jitter 0.5 the delay lies between half and all
// of the exponential delay; a fixed rnd makes it deterministic.
func ExamplePolicy_Delay_jitter() {
	p := backoff.Policy{Base: 2 * time.Second, Max: time.Minute, Jitter: 0.5}
	for _, r := range []float64{0, 0.5, 0.999} {
		fmt.Println(p.Delay(1, func() float64 { return r }))
	}
	// Output:
	// 2s
	// 1.5s
	// 1.001s
}

// JitterSymmetric spreads a delay both ways around the exponential delay
// instead of only shortening it: with Jitter 0.5 the delay lies between
// 0.5 and 1.5 times the base delay, still never above Max.
func ExamplePolicy_Delay_symmetricJitter() {
	p := backoff.Policy{Base: 2 * time.Second, Max: time.Minute, Jitter: 0.5, JitterMode: backoff.JitterSymmetric}
	for _, r := range []float64{0, 0.5, 0.75} {
		fmt.Println(p.Delay(1, func() float64 { return r }))
	}
	// Output:
	// 1s
	// 2s
	// 2.5s
}

// Validate rejects a policy whose fields are out of range; Retry does the
// same before its first call.
func ExamplePolicy_Validate() {
	p := backoff.Policy{Base: time.Minute, Max: time.Second}
	fmt.Println(p.Validate())
	// Output: backoff: invalid policy: max 1s is below base 1m0s
}
