package interactive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
)

// EventKind says what an [Event] reports.
type EventKind string

// The kinds of events.
const (
	// EventState: the session's state, sent first and again whenever the
	// status changes (State).
	EventState EventKind = "state"
	// EventTurn: a turn ended (State holds the state it ended in).
	EventTurn EventKind = "turn"
	// EventSize: the grid changed (Size).
	EventSize EventKind = "size"
	// EventTitle: the window title changed (Title).
	EventTitle EventKind = "title"
	// EventFinished: the program ended (State is PhaseFinished, End says
	// how). It is the last event.
	EventFinished EventKind = "finished"
)

// Event is one thing that happened to a session.
type Event struct {
	Kind  EventKind
	State State
	Size  *core.Size
	Title string
	End   *core.TerminalEnd
}

// Events follows the session: first its current state, then every change,
// until the terminal finishes (the last event is EventFinished) or ctx ends.
// A failure is yielded once, and ends the sequence; ending ctx yields its
// error. Events are never lost to a slow consumer: when the core drops
// some, Events asks again and reports the state. A core without events is
// polled at the Client's poll interval, which reports states and the end only.
func (s *Session) Events(ctx context.Context) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		if !s.c.core.HasMethod("events.subscribe") {
			s.poll(ctx, yield)
			return
		}
		sub, err := s.c.core.Subscribe(ctx, core.SubscribeRequest{Terminal: s.addr()})
		if err != nil {
			yield(Event{}, fmt.Errorf("interactive: events: %w", err))
			return
		}
		defer func() { _ = sub.Close() }()
		var last State
		report := func(force bool) (cont bool) {
			t, err := s.fetch(ctx)
			if err != nil {
				yield(Event{}, err)
				return false
			}
			st := Classify(*t)
			if st.Phase == PhaseFinished {
				end := endOf(*t)
				yield(Event{Kind: EventFinished, State: st, End: &end}, nil)
				return false
			}
			if force || st != last {
				last = st
				return yield(Event{Kind: EventState, State: st}, nil)
			}
			return true
		}
		if !report(true) {
			return
		}
		for {
			ev, err := sub.Next(ctx)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					yield(Event{}, fmt.Errorf("interactive: events: %w", err))
				}
				return
			}
			switch ev.Type { //nolint:exhaustive // the other events do not concern one session
			case core.EventStatus, core.EventMissed, core.EventRestarted:
				if !report(false) {
					return
				}
			case core.EventTurn:
				if !report(false) {
					return
				}
				if !yield(Event{Kind: EventTurn, State: last}, nil) {
					return
				}
			case core.EventSize:
				if ev.Size != nil && !yield(Event{Kind: EventSize, Size: ev.Size}, nil) {
					return
				}
			case core.EventTitle:
				if ev.Title != nil && !yield(Event{Kind: EventTitle, Title: *ev.Title}, nil) {
					return
				}
			case core.EventFinished, core.EventRemoved:
				report(false)
				return
			}
		}
	}
}

// poll is Events for a core that offers no subscriptions.
func (s *Session) poll(ctx context.Context, yield func(Event, error) bool) {
	tick := time.NewTicker(s.c.poll)
	defer tick.Stop()
	var last State
	for first := true; ; first = false {
		t, err := s.fetch(ctx)
		if err != nil {
			yield(Event{}, err)
			return
		}
		st := Classify(*t)
		if st.Phase == PhaseFinished {
			end := endOf(*t)
			yield(Event{Kind: EventFinished, State: st, End: &end}, nil)
			return
		}
		if first || st != last {
			last = st
			if !yield(Event{Kind: EventState, State: st}, nil) {
				return
			}
		}
		select {
		case <-ctx.Done():
			yield(Event{}, fmt.Errorf("interactive: events: %w", ctx.Err()))
			return
		case <-tick.C:
		}
	}
}

// Wait returns the first state whose phase is one of until. With no phases it
// waits for a settled session: idle, done, blocked, error or finished. It
// looks at the current state first.
//
// Errors: the context's error; [ErrFinished] when the session finished and
// PhaseFinished is not among until; a *core.Error.
func (s *Session) Wait(ctx context.Context, until ...Phase) (State, error) {
	if len(until) == 0 {
		until = []Phase{PhaseIdle, PhaseDone, PhaseBlocked, PhaseError, PhaseFinished}
	}
	for ev, err := range s.Events(ctx) {
		if err != nil {
			return State{}, err
		}
		if ev.Kind != EventState && ev.Kind != EventFinished {
			continue
		}
		if slices.Contains(until, ev.State.Phase) {
			return ev.State, nil
		}
		if ev.Kind == EventFinished {
			return ev.State, ErrFinished
		}
	}
	return State{}, fmt.Errorf("interactive: wait: %w", io.ErrUnexpectedEOF)
}
