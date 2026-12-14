package router_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/router"
)

func streamOf(text string) []core.Event {
	return coretest.EventsOf(&core.Response{ID: "id-" + text, Model: "m", Parts: []core.Part{core.Text(text)}, Stop: core.StopEndTurn})
}

func TestStreamFailoverBeforeContent(t *testing.T) {
	t.Parallel()
	usage := core.Usage{Input: core.Int64(5)}
	broken := coretest.Step{
		Events: []core.Event{{Kind: core.EventStart, ResponseID: "from-a"}, {Kind: core.EventUsage, Usage: &usage}, {Kind: core.EventUnknown}},
		Err:    &core.Error{Kind: core.ErrorKindOverloaded},
	}
	a := named("a", broken)
	b := named("b", coretest.Step{Events: streamOf("b")})
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithRetry(router.RetryPolicy{MaxAttempts: 1}),
		router.WithObserver(func(d router.Decision) { dec = d }))
	evs, err := collectEvents(context.Background(), r, request())
	if err != nil {
		t.Fatal(err)
	}
	if err := coretest.ValidateEvents(evs); err != nil {
		t.Errorf("events malformed after failover: %v", err)
	}
	if evs[0].ResponseID != "id-b" {
		t.Errorf("start event is from %q, want b's", evs[0].ResponseID)
	}
	if len(dec.Tried) != 2 || dec.Tried[0].Committed || dec.Tried[0].Next != router.NextFailover {
		t.Errorf("decision = %+v", dec.Tried)
	}
}

func TestStreamHeldEventsFlushWithContent(t *testing.T) {
	t.Parallel()
	usage := core.Usage{Input: core.Int64(5)}
	evs := append([]core.Event{{Kind: core.EventUsage, Usage: &usage}}, streamOf("x")...)
	r := newRouter(t, []router.Candidate{{Provider: named("a", coretest.Step{Events: evs})}})
	got, err := collectEvents(context.Background(), r, request())
	if err != nil || len(got) != len(evs) {
		t.Fatalf("got %d events, %v; want %d", len(got), err, len(evs))
	}
	if got[0].Kind != core.EventUsage {
		t.Errorf("held event not delivered in order: %v", got[0].Kind)
	}
}

func TestStreamRetryBeforeContent(t *testing.T) {
	t.Parallel()
	clk := newClock()
	a := named("a",
		coretest.Step{Events: []core.Event{{Kind: core.EventStart}}, Err: &core.Error{Kind: core.ErrorKindNetwork}},
		coretest.Step{Events: streamOf("again")})
	r := newRouter(t, []router.Candidate{{Provider: a}}, router.WithClock(clk), router.WithRand(zeroRand))
	resp, err := core.Collect(r.Stream(context.Background(), request()))
	if err != nil || resp.Text() != "again" || len(clk.Waits()) != 1 {
		t.Errorf("got %v, %v, waits %v", resp, err, clk.Waits())
	}
}

func TestStreamErrorAfterContentIsNotRetried(t *testing.T) {
	t.Parallel()
	partial := streamOf("partial")
	partial = partial[:3] // start, part_start, delta
	a := named("a", coretest.Step{Events: partial, Err: &core.Error{Kind: core.ErrorKindUpstream}}, okStep("again"))
	b := named("b", okStep("from b"))
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(newClock()),
		router.WithObserver(func(d router.Decision) { dec = d }))
	evs, err := collectEvents(context.Background(), r, request())
	if !errors.Is(err, core.ErrUpstream) || len(evs) != 3 {
		t.Fatalf("got %d events, %v", len(evs), err)
	}
	if len(a.Calls()) != 1 || len(b.Calls()) != 0 {
		t.Errorf("calls a=%d b=%d, want 1 and 0", len(a.Calls()), len(b.Calls()))
	}
	if !dec.Tried[0].Committed || dec.Tried[0].Next != router.NextReturn {
		t.Errorf("decision = %+v", dec.Tried)
	}
	// The failure still starts a cooldown.
	if !r.Status("a").Unavailable {
		t.Errorf("no cooldown after a mid-stream failure")
	}
}

func TestStreamFirstItemIsTheError(t *testing.T) {
	t.Parallel()
	r := newRouter(t, []router.Candidate{{Provider: named("a", failStep(core.ErrorKindAuthentication))}})
	n := 0
	for _, err := range r.Stream(context.Background(), request()) {
		n++
		if !errors.Is(err, core.ErrAuthentication) {
			t.Errorf("error = %v", err)
		}
	}
	if n != 1 {
		t.Errorf("yielded %d items, want 1", n)
	}
}

func TestStreamWithoutStopIsAProtocolError(t *testing.T) {
	t.Parallel()
	evs := streamOf("cut")
	evs = evs[:len(evs)-1]
	a := named("a", coretest.Step{Events: evs})
	b := named("b", okStep("from b"))
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}})
	_, err := collectEvents(context.Background(), r, request())
	if !errors.Is(err, core.ErrProtocol) || len(b.Calls()) != 0 {
		t.Errorf("error = %v, b calls %d", err, len(b.Calls()))
	}
	// Nothing at all before the end is also ambiguous.
	c := named("c", coretest.Step{Events: []core.Event{{Kind: core.EventStart}}})
	r = newRouter(t, []router.Candidate{{Provider: c}, {Provider: b}})
	if _, err := collectEvents(context.Background(), r, request()); !errors.Is(err, core.ErrProtocol) {
		t.Errorf("error = %v", err)
	}
}

func TestStreamConsumerStops(t *testing.T) {
	t.Parallel()
	var dec router.Decision
	b := named("b", okStep("x"))
	r := newRouter(t, []router.Candidate{{Provider: named("a", coretest.Step{Events: streamOf("hello")})}, {Provider: b}},
		router.WithObserver(func(d router.Decision) { dec = d }))
	n := 0
	for _, err := range r.Stream(context.Background(), request()) {
		if err != nil {
			t.Fatal(err)
		}
		if n++; n == 2 {
			break
		}
	}
	if n != 2 || len(b.Calls()) != 0 {
		t.Errorf("n = %d, b calls %d", n, len(b.Calls()))
	}
	if len(dec.Tried) != 1 || dec.Tried[0].Next != router.NextReturn || r.Status("a").Unavailable {
		t.Errorf("decision = %+v", dec)
	}
}

func TestStreamConsumerStopsWhileFlushingHeldEvents(t *testing.T) {
	t.Parallel()
	usage := core.Usage{Input: core.Int64(1)}
	evs := append([]core.Event{{Kind: core.EventStart}, {Kind: core.EventUsage, Usage: &usage}}, streamOf("x")[1:]...)
	r := newRouter(t, []router.Candidate{{Provider: named("a", coretest.Step{Events: evs})}})
	for _, err := range r.Stream(context.Background(), request()) {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
}

func TestStreamStalledContextEnds(t *testing.T) {
	t.Parallel()
	a := coretest.FakeFor(coretest.Scenario{Stall: true})
	b := named("b", okStep("x"))
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	evs, err := collectEvents(ctx, r, request())
	if !errors.Is(err, core.ErrTimeout) || len(evs) == 0 || len(b.Calls()) != 0 {
		t.Errorf("got %d events, %v, b calls %d", len(evs), err, len(b.Calls()))
	}
}
