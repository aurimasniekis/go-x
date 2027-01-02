package live_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/policy/live"
)

// flags stands for a database or a service that holds a versioned document.
type flags struct {
	sequence uint64
	beta     bool
	down     bool
}

func (f *flags) load(_ context.Context, have uint64) (live.Snapshot[bool], error) {
	switch {
	case f.down:
		return live.Snapshot[bool]{}, errors.New("flags: database is down")
	case have == f.sequence:
		return live.Snapshot[bool]{}, live.ErrUnchanged
	}

	return live.Snapshot[bool]{
		Value:    f.beta,
		Revision: fmt.Sprintf("v%d", f.sequence),
		Sequence: f.sequence,
	}, nil
}

// A Value refuses to serve until it has loaded, and again when its source has
// not confirmed it for longer than the maximum age.
func Example() {
	ctx := context.Background()
	source := &flags{sequence: 1, beta: true}
	now := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

	value, err := live.New(source.load, live.WithClock(now))
	if err != nil {
		fmt.Println(err)

		return
	}

	_, err = value.Get()
	fmt.Println(err)

	// Programs call value.Run in a goroutine; this loads once.
	snapshot, err := value.GetFresh(ctx, 0)
	fmt.Println(snapshot.Value, snapshot.Revision, err)

	source.down = true

	now.Advance(time.Minute)
	snapshot, err = value.Get()
	fmt.Println(snapshot.Value, err)

	now.Advance(time.Second)
	_, err = value.Get()
	fmt.Println(err)
	// Output:
	// live: not loaded
	// true v1 <nil>
	// true <nil>
	// live: stale
}

// One operation can demand a fresher value than the rest of the program.
func ExampleValue_GetFresh() {
	ctx := context.Background()
	source := &flags{sequence: 1}

	value, err := live.New(source.load)
	if err != nil {
		fmt.Println(err)

		return
	}

	first, err := value.GetFresh(ctx, time.Second)
	fmt.Println(first.Revision, err)

	source.sequence, source.beta = 2, true

	// Confirmed less than a second ago: no load.
	again, err := value.GetFresh(ctx, time.Second)
	fmt.Println(again.Revision, err)

	// A maximum age of 0 always asks the source.
	latest, err := value.GetFresh(ctx, 0)
	fmt.Println(latest.Revision, err)
	// Output:
	// v1 <nil>
	// v1 <nil>
	// v2 <nil>
}

// Run keeps the value fresh; Kick passes on a hint that the source changed,
// and OnChange reports every swap.
func ExampleValue_Run() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	source := &flags{sequence: 1}

	value, err := live.New(source.load, live.WithInterval(15*time.Second))
	if err != nil {
		fmt.Println(err)

		return
	}

	changes := make(chan string)
	value.OnChange(func(s live.Snapshot[bool]) { changes <- s.Revision })

	done := make(chan error)
	go func() { done <- value.Run(ctx) }()

	fmt.Println(<-changes)
	value.Kick() // nothing changed: no OnChange

	cancel()
	fmt.Println(<-done)
	// Output:
	// v1
	// live: run: context canceled
}

// MaxAge tells code that keeps acting on a value when to look again: without
// another confirmation the value is served up to this long after the last one.
func ExampleValue_MaxAge() {
	now := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	source := &flags{sequence: 1}

	value, err := live.New(source.load, live.WithClock(now), live.WithMaxAge(30*time.Second))
	if err != nil {
		fmt.Println(err)

		return
	}

	if _, err := value.GetFresh(context.Background(), 0); err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(value.MaxAge())

	until := value.Status().ConfirmedAt.Add(value.MaxAge())
	now.Advance(until.Sub(now.Now()))

	_, err = value.Get()
	fmt.Println(err)

	now.Advance(time.Nanosecond)

	_, err = value.Get()
	fmt.Println(err)
	// Output:
	// 30s
	// <nil>
	// live: stale
}

// Status says which version is in use and how current it is, for health
// checks and reports of convergence.
func ExampleValue_Status() {
	source := &flags{sequence: 7}

	value, err := live.New(source.load)
	if err != nil {
		fmt.Println(err)

		return
	}

	if _, err := value.GetFresh(context.Background(), 0); err != nil {
		fmt.Println(err)

		return
	}

	source.down = true
	_, err = value.GetFresh(context.Background(), 0)
	fmt.Println(errors.Is(err, live.ErrStale))

	status := value.Status()
	fmt.Println(status.Revision, status.Sequence, status.Fresh, status.Failures)
	fmt.Println(status.LastError)
	// Output:
	// true
	// v7 7 true 1
	// live: load: flags: database is down
}
