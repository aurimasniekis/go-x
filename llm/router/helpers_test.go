package router_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/router"
)

// instantClock is a fake clock whose timers fire at once and are recorded,
// so retry waits cost no time. Advance moves Now.
type instantClock struct {
	*clock.Fake

	mu    sync.Mutex
	waits []time.Duration
}

func newClock() *instantClock {
	return &instantClock{Fake: clock.NewFake(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))}
}

func (c *instantClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.waits = append(c.waits, d)
	c.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

func (c *instantClock) Waits() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.waits...)
}

func zeroRand() float64 { return 0 }

func okStep(text string) coretest.Step {
	return coretest.Step{Response: &core.Response{
		ID: "r", Model: "m", Parts: []core.Part{core.Text(text)}, Stop: core.StopEndTurn,
	}}
}

func failStep(kind core.ErrorKind) coretest.Step {
	return coretest.Step{Err: &core.Error{Kind: kind, Status: 500}}
}

func ambiguousStep(kind core.ErrorKind) coretest.Step {
	return coretest.Step{Err: &core.Error{Kind: kind, Executed: true}}
}

func named(name string, steps ...coretest.Step) *coretest.Fake {
	f := coretest.NewFake(steps...)
	f.ProviderName = name
	return f
}

func request() *core.Request {
	return &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}}
}

func newRouter(t *testing.T, cands []router.Candidate, opts ...router.Option) *router.Router {
	t.Helper()
	r, err := router.New(cands, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

func gen(t *testing.T, r *router.Router) (string, error) {
	t.Helper()
	resp, err := r.Generate(context.Background(), request())
	if err != nil {
		return "", err
	}
	return resp.Text(), nil
}

func collectEvents(ctx context.Context, p core.Provider, req *core.Request) ([]core.Event, error) {
	var evs []core.Event
	for ev, err := range p.Stream(ctx, req) {
		if err != nil {
			return evs, err
		}
		evs = append(evs, ev)
	}
	return evs, nil
}
