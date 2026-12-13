// Package coretest helps test code that uses [core.Provider]: [Fake] is a
// scriptable provider, and [Conformance] is a behavioral suite every
// adapter runs against its own fake HTTP server.
package coretest

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"sync"

	"github.com/aurimasniekis/go-x/llm/core"
)

// ErrScriptExhausted is returned by a [Fake] that has run out of steps.
var ErrScriptExhausted = errors.New("coretest: fake has no more scripted steps")

// Step is one scripted reply of a [Fake]. Set Response, or Events, or neither
// with Err. Events may be followed by Err to model a stream that breaks.
type Step struct {
	// Response is returned by Generate as is, and replayed by Stream as
	// events (see [EventsOf]).
	Response *core.Response
	// Events are yielded by Stream, and folded by Generate with
	// [core.Collect].
	Events []core.Event
	// Err fails the call. With Events, the events are yielded first.
	Err error
	// Check, when set, inspects the request; a non-nil error fails the
	// call with an invalid-request [core.Error].
	Check func(*core.Request) error
	// Hold, when true, makes the call wait after its events until the
	// context ends and then fail with a canceled or timeout error, to
	// model a stalled stream.
	Hold bool
}

// Fake is a [core.Provider] that replays scripted [Step] values in order,
// one per call, and records the requests it received. The zero value fails
// every call with [ErrScriptExhausted]. A Fake is safe for concurrent use.
type Fake struct {
	// ProviderName is returned by Name; empty means "fake".
	ProviderName string
	// ModelList, when set, is returned by Models.
	ModelList []core.ModelInfo

	mu    sync.Mutex
	steps []Step
	calls []*core.Request
}

// NewFake returns a Fake that will replay steps.
func NewFake(steps ...Step) *Fake { return &Fake{steps: steps} }

// Name implements [core.Provider].
func (f *Fake) Name() string {
	if f.ProviderName == "" {
		return "fake"
	}
	return f.ProviderName
}

// Push appends steps to the script.
func (f *Fake) Push(steps ...Step) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, steps...)
}

// Calls returns the requests received so far, oldest first.
func (f *Fake) Calls() []*core.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*core.Request(nil), f.calls...)
}

// Models implements [core.ModelLister], returning ModelList.
func (f *Fake) Models(context.Context) ([]core.ModelInfo, error) {
	return append([]core.ModelInfo(nil), f.ModelList...), nil
}

func (f *Fake) next(req *core.Request) (Step, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	if err := req.Validate(); err != nil {
		return Step{}, f.stamp(err)
	}
	if len(f.steps) == 0 {
		return Step{}, &core.Error{Kind: core.ErrorKindUpstream, Provider: f.Name(), Err: ErrScriptExhausted}
	}
	s := f.steps[0]
	f.steps = f.steps[1:]
	if s.Check != nil {
		if err := s.Check(req); err != nil {
			return Step{}, &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: f.Name(), Message: err.Error()}
		}
	}
	return s, nil
}

func (f *Fake) stamp(err error) error {
	if ce, ok := errors.AsType[*core.Error](err); ok {
		c := *ce
		c.Provider = f.Name()
		return &c
	}
	return err
}

func ctxErr(name string, ctx context.Context) error { //nolint:revive // helper keeps the name first for readability
	err := ctx.Err()
	if err == nil {
		return nil
	}
	kind := core.ErrorKindCanceled
	if errors.Is(err, context.DeadlineExceeded) {
		kind = core.ErrorKindTimeout
	}
	return &core.Error{Kind: kind, Provider: name, Err: err}
}

// Generate implements [core.Provider].
func (f *Fake) Generate(ctx context.Context, req *core.Request) (*core.Response, error) {
	if err := ctxErr(f.Name(), ctx); err != nil {
		return nil, err
	}
	s, err := f.next(req)
	if err != nil {
		return nil, err
	}
	if s.Response != nil && s.Err == nil {
		return s.Response, nil
	}
	resp, err := core.Collect(func(yield func(core.Event, error) bool) {
		f.play(ctx, s, yield)
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// Stream implements [core.Provider].
func (f *Fake) Stream(ctx context.Context, req *core.Request) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		if err := ctxErr(f.Name(), ctx); err != nil {
			yield(core.Event{}, err)
			return
		}
		s, err := f.next(req)
		if err != nil {
			yield(core.Event{}, err)
			return
		}
		f.play(ctx, s, yield)
	}
}

func (f *Fake) play(ctx context.Context, s Step, yield func(core.Event, error) bool) {
	events := s.Events
	if events == nil && s.Response != nil {
		events = EventsOf(s.Response)
	}
	for i := range events {
		if err := ctxErr(f.Name(), ctx); err != nil {
			yield(core.Event{}, err)
			return
		}
		if !yield(events[i], nil) {
			return
		}
	}
	if s.Hold {
		<-ctx.Done()
		yield(core.Event{}, ctxErr(f.Name(), ctx))
		return
	}
	if s.Err != nil {
		yield(core.Event{}, f.stamp(s.Err))
	}
}

// EventsOf returns the events a well-behaved stream would send for resp:
// start, each part (text and reasoning in one delta, tool calls with their
// arguments in one delta), usage if reported, and stop.
func EventsOf(resp *core.Response) []core.Event {
	evs := []core.Event{{
		Kind: core.EventStart, ResponseID: resp.ID, Model: resp.Model,
		Losses: resp.Losses, RateLimits: resp.RateLimits,
	}}
	for i, p := range resp.Parts {
		start := p
		var delta string
		switch p.Kind {
		case core.PartText, core.PartRefusal:
			delta, start.Text = p.Text, ""
		case core.PartReasoning:
			if p.Reasoning != nil {
				r := *p.Reasoning
				delta, r.Text = r.Text, ""
				start.Reasoning = &r
			}
		case core.PartToolCall:
			if p.ToolCall != nil {
				c := *p.ToolCall
				delta, c.Arguments = string(c.Arguments), nil
				start.ToolCall = &c
			}
		case core.PartSealed:
			if p.Sealed != nil {
				s := *p.Sealed
				delta, s.Data = s.Data, ""
				start.Sealed = &s
			}
		case core.PartImage, core.PartDocument, core.PartToolResult:
		}
		evs = append(evs, core.Event{Kind: core.EventPartStart, Index: i, Part: &start})
		if delta != "" {
			evs = append(evs, core.Event{Kind: core.EventDelta, Index: i, Delta: delta})
		}
		evs = append(evs, core.Event{Kind: core.EventPartStop, Index: i})
	}
	if resp.Usage != (core.Usage{}) {
		u := resp.Usage
		evs = append(evs, core.Event{Kind: core.EventUsage, Usage: &u})
	}
	return append(evs, core.Event{Kind: core.EventStop, Stop: resp.Stop, StopSequence: resp.StopSequence})
}

// ErrMalformedStream is wrapped by the errors [ValidateEvents] returns.
var ErrMalformedStream = errors.New("coretest: malformed event stream")

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMalformedStream, fmt.Sprintf(format, args...))
}

// ValidateEvents checks that events follow the order documented on
// [core.EventKind]: a start first, parts opened before their deltas and
// closed once, indices consecutive, and exactly one stop, last. It returns
// nil for a well-formed stream and an error wrapping [ErrMalformedStream]
// otherwise.
func ValidateEvents(events []core.Event) error {
	if len(events) == 0 || events[0].Kind != core.EventStart {
		return malformed("stream does not begin with a start event")
	}
	open := map[int]bool{}
	next := 0
	for i := 1; i < len(events); i++ {
		ev := &events[i]
		switch ev.Kind {
		case core.EventStart:
			return malformed("second start event at %d", i)
		case core.EventPartStart:
			if ev.Index != next || ev.Part == nil {
				return malformed("part_start at %d has index %d, want %d", i, ev.Index, next)
			}
			open[ev.Index] = true
			next++
		case core.EventDelta, core.EventPartStop:
			if !open[ev.Index] {
				return malformed("%s at %d for part %d which is not open", ev.Kind, i, ev.Index)
			}
			if ev.Kind == core.EventPartStop {
				open[ev.Index] = false
			}
		case core.EventStop:
			if i != len(events)-1 {
				return malformed("events after stop (stop at %d of %d)", i, len(events))
			}
			for idx, o := range open {
				if o {
					return malformed("part %d still open at stop", idx)
				}
			}
			return nil
		case core.EventUsage, core.EventUnknown:
		}
	}
	return malformed("stream has no stop event")
}
