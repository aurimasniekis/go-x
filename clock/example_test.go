package clock_test

import (
	"context"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

// Session expires a fixed time after it starts. It takes a clock.Clock so
// tests can control time.
type Session struct {
	clock   clock.Clock
	started time.Time
}

func NewSession(c clock.Clock) *Session { return &Session{clock: c, started: c.Now()} }

func (s *Session) Expired() bool { return s.clock.Now().Sub(s.started) >= 30*time.Minute }

// Code that reads the time takes a Clock. Production passes clock.System();
// a test passes a Fake and moves it.
func Example() {
	fake := clock.NewFake(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC))
	s := NewSession(fake)

	fake.Advance(29 * time.Minute)
	fmt.Println(s.Expired())

	fake.Advance(time.Minute)
	fmt.Println(s.Expired())

	// In production:
	_ = NewSession(clock.System())

	// Output:
	// false
	// true
}

// System's Now is always in UTC, whatever the machine's time zone.
func ExampleSystem() {
	fmt.Println(clock.System().Now().Location())
	// Output: UTC
}

// A Fake moves only when told to; due timers fire, in deadline order, with
// their deadline.
func ExampleFake() {
	fake := clock.NewFake(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC))

	soon := fake.After(time.Second)
	later := fake.After(time.Hour)
	fmt.Println("pending:", fake.Waiters())

	fake.Advance(time.Minute)
	fmt.Println("fired:", (<-soon).Format(time.TimeOnly))
	fmt.Println("pending:", fake.Waiters())

	fake.Set(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	fmt.Println("fired:", (<-later).Format(time.TimeOnly))

	// Output:
	// pending: 2
	// fired: 09:00:01
	// pending: 1
	// fired: 10:00:00
}

// AwaitWaiters lets a test advance the clock only once a goroutine is
// waiting on it: no sleeps, no races.
func ExampleFake_AwaitWaiters() {
	fake := clock.NewFake(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC))

	done := make(chan string)
	go func() {
		<-fake.After(5 * time.Second) // e.g. a retry backoff
		done <- "retried at " + fake.Now().Format(time.TimeOnly)
	}()

	if err := fake.AwaitWaiters(context.Background(), 1); err != nil {
		fmt.Println(err)

		return
	}

	fake.Advance(5 * time.Second)
	fmt.Println(<-done)

	// Output: retried at 09:00:05
}

// Frozen reports the same instant every time, for stable output, while its
// timers still run on the wall clock.
func ExampleFrozen() {
	c := clock.Frozen{At: time.Date(2026, 1, 1, 11, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60))}

	fmt.Println(c.Now())
	fmt.Println(c.Now().Equal(c.Now()))

	// Output:
	// 2026-01-01 09:00:00 +0000 UTC
	// true
}

// Micros stores an instant in an integer column; FromMicros reads it back
// in UTC. Precision below a microsecond is dropped.
func ExampleMicros() {
	t := time.Date(2026, 1, 1, 0, 0, 0, 123_456_789, time.UTC)

	n := clock.Micros(t)
	fmt.Println(n)
	fmt.Println(clock.FromMicros(n).Format(time.RFC3339Nano))

	// Output:
	// 1767225600123456
	// 2026-01-01T00:00:00.123456Z
}
