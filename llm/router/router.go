package router

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/core"
)

// Router is a [core.Provider] that serves each request from a set of
// candidates; see the package documentation for the rules it follows.
// Create it with [New]. A Router is safe for concurrent use; its cooldown
// state is shared by all calls.
type Router struct {
	cfg   config
	cands []Candidate
	retry RetryPolicy
	cool  CooldownPolicy

	mu       sync.Mutex // guards cooling and rr
	cooling  map[string]cooldown
	rr       uint64
	randMu   sync.Mutex // serializes cfg.rnd
	userRand func() float64
}

type cooldown struct {
	until time.Time
	err   *core.Error
}

var _ core.Provider = (*Router)(nil)

// New returns a router over candidates, which keep their order as the
// default priority. It returns an error wrapping [ErrInvalidOption] when
// there are no candidates, a candidate has no provider or a negative
// weight, two candidates share a name, or an option is invalid.
func New(candidates []Candidate, opts ...Option) (*Router, error) {
	c := config{name: "router", clock: clock.System()}
	for _, o := range opts {
		o(&c)
	}
	if c.err != nil {
		return nil, c.err
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%w: no candidates", ErrInvalidOption)
	}
	if c.failover == nil {
		WithFailover(DefaultFailoverKinds()...)(&c)
	}
	r := &Router{cfg: c, retry: c.retry.resolved(), cool: c.cooldown.resolved(), cooling: map[string]cooldown{}}
	seen := map[string]bool{}
	for _, cand := range candidates {
		cand, err := cand.normalize()
		if err != nil {
			return nil, err
		}
		if seen[cand.Name] {
			return nil, fmt.Errorf("%w: duplicate candidate name %q", ErrInvalidOption, cand.Name)
		}
		seen[cand.Name] = true
		r.cands = append(r.cands, cand)
	}
	r.userRand = c.rnd
	if r.userRand == nil {
		r.userRand = rand.Float64
	}
	return r, nil
}

// Name implements [core.Provider]; see [WithName].
func (r *Router) Name() string { return r.cfg.name }

func (r *Router) rand() float64 {
	r.randMu.Lock()
	defer r.randMu.Unlock()
	return r.userRand()
}

// Status reports whether the candidate with this name is cooling down
// after failures, from the router's own bookkeeping (a [Health] source is
// not consulted). An unknown name reports the zero, available, status.
func (r *Router) Status(candidate string) Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	cd, ok := r.cooling[candidate]
	if !ok || !cd.until.After(r.cfg.clock.Now()) {
		return Status{}
	}
	return Status{Unavailable: true, Until: cd.until, Reason: "cooling down: " + cd.err.Error()}
}

// Generate implements [core.Provider]. See the package documentation for
// the retry and failover rules; the error of a failed call is a
// [*RouteError].
func (r *Router) Generate(ctx context.Context, req *core.Request) (*core.Response, error) {
	var resp *core.Response
	attempt := func(ctx context.Context, c *Candidate, creq *core.Request) (bool, error) {
		rs, err := c.Provider.Generate(ctx, creq)
		if err != nil {
			return false, err
		}
		if rs == nil {
			return false, &core.Error{
				Kind: core.ErrorKindProtocol, Provider: c.Provider.Name(), Executed: true,
				Message: "provider returned neither a response nor an error",
			}
		}
		resp = rs
		return false, nil
	}
	if _, err := r.route(ctx, req, false, attempt); err != nil {
		return nil, err
	}
	return resp, nil
}

// Stream implements [core.Provider]. Events of a failed attempt that were
// held back (start, usage, unknown) are dropped; the caller sees one start
// event and the content of the attempt that delivered it. A failure
// before any content is retried or failed over; the error of a call that
// could not be served is yielded as the first item. A failure after content
// ends the stream with that error. Stopping the iteration early cancels the
// request.
func (r *Router) Stream(ctx context.Context, req *core.Request) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		stopped := false
		attempt := func(ctx context.Context, c *Candidate, creq *core.Request) (bool, error) {
			var held []core.Event
			committed, sawStop := false, false
			for ev, err := range c.Provider.Stream(ctx, creq) {
				if err != nil {
					return committed, err
				}
				if !committed {
					if !isContent(ev.Kind) {
						held = append(held, ev)
						continue
					}
					committed = true
					for i := range held {
						if !yield(held[i], nil) {
							stopped = true
							return true, errConsumerStopped
						}
					}
					held = nil
				}
				sawStop = sawStop || ev.Kind == core.EventStop
				if !yield(ev, nil) {
					stopped = true
					return true, errConsumerStopped
				}
			}
			if !sawStop {
				return committed, &core.Error{
					Kind: core.ErrorKindProtocol, Provider: c.Provider.Name(), Executed: true,
					Message: "stream ended without a stop event",
				}
			}
			return committed, nil
		}
		if _, err := r.route(ctx, req, true, attempt); err != nil && !stopped {
			yield(core.Event{}, err)
		}
	}
}

func isContent(k core.EventKind) bool {
	return k == core.EventPartStart || k == core.EventDelta || k == core.EventPartStop || k == core.EventStop
}

// errConsumerStopped is the internal signal that the caller stopped
// reading a stream.
var errConsumerStopped = errors.New("router: consumer stopped the stream")

func (r *Router) log(ctx context.Context, level slog.Level, msg string, args ...any) {
	if r.cfg.logger != nil {
		r.cfg.logger.Log(ctx, level, msg, args...)
	}
}

// ctxError converts the end of ctx into a classified error.
func (r *Router) ctxError(ctx context.Context, msg string) *core.Error {
	kind := core.ErrorKindCanceled
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		kind = core.ErrorKindTimeout
	}
	return &core.Error{Kind: kind, Provider: r.cfg.name, Message: msg, Err: context.Cause(ctx)}
}

func names(cs []*Candidate) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}
