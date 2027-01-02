package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

// askedClock is a fake clock that tells which timers were asked for.
type askedClock struct {
	*clock.Fake
	asked chan time.Duration
}

func (c askedClock) After(d time.Duration) <-chan time.Time {
	ch := c.Fake.After(d)
	c.asked <- d
	return ch
}

// The longest a flow that the new policy refuses stays open after Invalidate:
// a re-decision that was already running answers from the old policy just
// before its decide timeout, and the next one gets no turn until its sweep
// deadline.
func TestWorstCaseAfterInvalidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		opts  []Option
		first time.Duration // how long the running re-decision may go on
		want  time.Duration
	}{
		{"defaults", nil, 10 * time.Second, 40 * time.Second},
		{"decide timeout above the sweep deadline", []Option{WithDecideTimeout(time.Hour)}, 30 * time.Second, time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := askedClock{clock.NewFake(time.Now()), make(chan time.Duration, 100)}
			asked, answer := make(chan struct{}), make(chan bool)
			g, err := New(append(tt.opts, WithClock(clk), WithDecider(DeciderFunc(
				func(_ context.Context, _ Operation, first bool) (Verdict, error) {
					if first {
						return Verdict{Allow: true}, nil
					}
					asked <- struct{}{}
					return Verdict{Allow: <-answer}, nil
				})))...)
			if err != nil {
				t.Fatal(err)
			}
			f, ref := g.open(t.Context(), Identity{ID: "a"}, nil)
			if ref != nil {
				t.Fatal(ref)
			}
			defer g.close(f)
			d, ref := g.authorize(f, Operation{FlowID: f.id})
			if ref != nil {
				t.Fatal(ref)
			}
			f.run(d)

			g.Invalidate() // an earlier change
			<-asked        // the flow is being decided again
			for len(clk.asked) > 0 {
				<-clk.asked
			}
			start := clk.Now()
			g.Invalidate() // the change that refuses the flow
			clk.Advance(tt.first - time.Millisecond)
			// Every turn is taken by the time the flow asks for the next one.
			full := make(chan struct{}, 1)
			full <- struct{}{}
			g.mu.Lock()
			g.sweep = full
			g.mu.Unlock()
			answer <- true // from the old policy

			timeout := time.After(10 * time.Second)
			select {
			case got := <-clk.asked:
				if got != defaultSweepDeadline {
					t.Fatalf("a timer of %s, want the sweep deadline", got)
				}
			case <-timeout:
				t.Fatal("the flow was not decided again")
			}
			clk.Advance(defaultSweepDeadline - time.Millisecond)
			if err := f.ctx.Err(); err != nil {
				t.Fatalf("cut early: %v", context.Cause(f.ctx))
			}
			clk.Advance(time.Millisecond)
			select {
			case <-f.ctx.Done():
			case <-timeout:
				t.Fatal("not cut")
			}
			if !errors.Is(context.Cause(f.ctx), errRevoked) {
				t.Errorf("cause %v", context.Cause(f.ctx))
			}
			// The millisecond by which the first answer beat its timeout.
			if got := clk.Now().Sub(start); got != tt.want-time.Millisecond {
				t.Errorf("cut %s after Invalidate, want %s", got, tt.want-time.Millisecond)
			}
		})
	}
}
