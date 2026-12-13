package audit

import (
	"context"
	"errors"
	"maps"
	"sync"
)

// Sink stores or forwards audit events. Write gets an event completed by a
// [Recorder] and must keep every field as given: [audittest.Run] checks
// that. Write may be called concurrently; it should return an error when
// the event was not stored, and must not keep or change e.Details after it
// returns (copy the map if you keep it).
//
// [audittest.Run]: https://pkg.go.dev/github.com/aurimasniekis/go-x/audit/audittest#Run
type Sink interface {
	Write(ctx context.Context, e Event) error
}

// SinkFunc adapts a function to a [Sink].
type SinkFunc func(ctx context.Context, e Event) error

// Write calls f(ctx, e).
func (f SinkFunc) Write(ctx context.Context, e Event) error { return f(ctx, e) }

// Tee returns a Sink that writes every event to each of sinks in order,
// skipping nil ones. It tries every sink even when one fails and returns
// the failures joined with errors.Join, or nil. It is safe for concurrent
// use if each sink is.
func Tee(sinks ...Sink) Sink {
	return tee(sinks)
}

type tee []Sink

func (t tee) Write(ctx context.Context, e Event) error {
	var errs []error
	for _, s := range t {
		if s == nil {
			continue
		}
		if err := s.Write(ctx, e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// MemorySink keeps events in memory, in write order. It is meant for tests
// and examples: it never forgets an event, so don't use it for a
// long-running program's audit log.
//
// Write copies the event's details map (the top level only; nested maps and
// slices are shared). The zero MemorySink is ready to use. A MemorySink is
// safe for concurrent use and must not be copied after first use.
type MemorySink struct {
	mu     sync.Mutex
	events []Event
}

// Write appends e and returns nil.
func (m *MemorySink) Write(_ context.Context, e Event) error {
	e.Details = maps.Clone(e.Details)
	m.mu.Lock()
	m.events = append(m.events, e)
	m.mu.Unlock()
	return nil
}

// Events returns a copy of the events written so far, oldest first. Each
// event's details map is copied too.
func (m *MemorySink) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Event, len(m.events))
	for i := range m.events {
		out[i] = m.events[i]
		out[i].Details = maps.Clone(m.events[i].Details)
	}
	return out
}

// Len returns the number of events written so far.
func (m *MemorySink) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.events)
}

// Reset forgets every event.
func (m *MemorySink) Reset() {
	m.mu.Lock()
	m.events = nil
	m.mu.Unlock()
}
