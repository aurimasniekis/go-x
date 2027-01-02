package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"sync/atomic"
	"time"
)

// attempt is one authentication that has not registered a flow yet.
type attempt struct {
	done bool
}

// flow is one open request, stream or tunnel.
type flow struct {
	id       string
	identity Identity
	ctx      context.Context //nolint:containedctx // a flow is the lifetime of one request, made cancelable
	cancel   context.CancelCauseFunc
	decided  chan decision // at most one, for the watcher
	watched  chan struct{} // closed when the watcher has returned
	sent     atomic.Bool   // something has been started toward the upstream

	// Guarded by the gateway's mu.
	route      *route // of a service endpoint
	seen       Flow   // what CutWhere is shown
	running    bool   // a decision let it run
	generation uint64 // of the gateway at the latest such decision
}

// decision is what an allowed flow runs under.
type decision struct {
	op         Operation
	verdict    Verdict
	generation uint64 // of the gateway when verdict was asked for
	tunnel     bool   // an opaque tunnel, not an inspected connection
}

func (g *Gateway) beginAttempt() *attempt {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := &attempt{}
	if g.attempts == nil {
		g.attempts = map[*attempt]uint64{}
	}
	g.attempts[a] = g.disconnects
	return a
}

func (g *Gateway) endAttempt(a *attempt) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.endAttemptLocked(a)
}

func (g *Gateway) endAttemptLocked(a *attempt) {
	if a == nil || a.done {
		return
	}
	a.done = true
	delete(g.attempts, a)
	if len(g.attempts) == 0 {
		clear(g.disconnected)
	}
}

// open registers a flow. a is nil for a request inside an inspected
// connection, whose context already ends with the connection's flow.
func (g *Gateway) open(parent context.Context, id Identity, a *attempt) (*flow, *refusal) {
	g.mu.Lock()
	defer g.mu.Unlock()
	defer g.endAttemptLocked(a)
	switch {
	case a != nil && g.disconnected[id.ID] > g.attempts[a]:
		return nil, refusalFor(errDisconnected)
	case g.forced:
		return nil, refusalFor(errShutdown)
	case parent.Err() != nil:
		return nil, refusalFor(context.Cause(parent))
	case !id.ExpiresAt.IsZero() && !id.ExpiresAt.After(g.clock.Now()):
		return nil, refusalFor(errExpired)
	case g.perIdentity[id.ID] >= g.maxFlows || len(g.flows) >= g.maxTotalFlows:
		return nil, refuseFlows()
	}
	f := &flow{id: newFlowID(), identity: id, decided: make(chan decision, 1), watched: make(chan struct{})}
	f.seen.Identity = id
	f.ctx, f.cancel = context.WithCancelCause(parent)
	if g.flows == nil {
		g.flows, g.perIdentity = map[*flow]struct{}{}, map[string]int{}
	}
	g.flows[f] = struct{}{}
	g.perIdentity[id.ID]++
	if !id.ExpiresAt.IsZero() {
		// Apart from the watcher, which can be waiting for its turn.
		go expire(f, g.clock.After(id.ExpiresAt.Sub(g.clock.Now())))
	}
	go g.watch(f)
	return f, nil
}

// close ends a flow and waits for its watcher.
func (g *Gateway) close(f *flow) {
	f.cancel(nil)
	<-f.watched
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.flows, f)
	if g.perIdentity[f.identity.ID]--; g.perIdentity[f.identity.ID] <= 0 {
		delete(g.perIdentity, f.identity.ID)
	}
}

// changes returns the generation and a channel closed at the next one.
func (g *Gateway) changes() (uint64, <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.invalidated == nil {
		g.invalidated = make(chan struct{})
	}
	return g.generation, g.invalidated
}

func (g *Gateway) sweepSlots() chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sweep == nil {
		g.sweep = make(chan struct{}, sweepWorkers)
	}
	return g.sweep
}

// expire cuts a flow when its identity does.
func expire(f *flow, expiry <-chan time.Time) {
	select {
	case <-expiry:
		f.cancel(errExpired)
	case <-f.ctx.Done():
	}
}

// watch cuts a flow when a re-decision refuses it.
func (g *Gateway) watch(f *flow) {
	defer close(f.watched)
	var (
		current *decision
		changed <-chan struct{}
		again   <-chan time.Time
	)
	for {
		if current != nil {
			var generation uint64
			generation, changed = g.changes()
			if generation != current.generation {
				if !g.redecide(f, current) {
					return
				}
				again = nil // the interval may have changed
				continue
			}
			if again == nil {
				again = g.clock.After(g.interval(current.verdict))
			}
		}
		select {
		case <-f.ctx.Done():
			return
		case d := <-f.decided:
			current = &d
		case <-changed:
		case <-again:
			again = nil
			if !g.redecide(f, current) {
				return
			}
		}
	}
}

// interval is how long an open flow goes on before it is decided again: the
// gateway's interval, or the Verdict's where that is shorter, and at least
// minRevalidate.
func (g *Gateway) interval(v Verdict) time.Duration {
	if v.Revalidate <= 0 {
		return g.revalidate
	}
	return min(g.revalidate, max(v.Revalidate, minRevalidate))
}

// redecide asks again about an open flow, and cuts it unless the answer still
// permits what the flow is doing. The wait for a turn and the decision together
// are bounded by the sweep deadline.
func (g *Gateway) redecide(f *flow, current *decision) bool {
	slots := g.sweepSlots()
	deadline := g.clock.After(g.sweepDeadline)
	select {
	case slots <- struct{}{}:
	case <-deadline:
		g.log.Warn("gateway: no turn for a re-decision", slog.String("flow", f.id))
		f.cancel(errRevoked)
		return false
	case <-f.ctx.Done():
		return false
	}
	defer func() { <-slots }()
	// A runtime.Goexit, as in the tunnel exceptions, ends the watcher: the flow
	// must not outlive it undecided.
	finished := false
	defer func() {
		if !finished {
			f.cancel(errRevoked)
		}
	}()
	kept := g.askAgain(f, current, deadline)
	finished = true
	return kept
}

// askAgain is one re-decision of a flow that has its turn.
func (g *Gateway) askAgain(f *flow, current *decision, deadline <-chan time.Time) bool {
	generation, _ := g.changes()
	op := current.op
	op.SentUpstream = f.sent.Load()
	v, err := g.decide(f.ctx, op, false, deadline)
	if err != nil {
		if f.ctx.Err() == nil {
			g.log.Warn("gateway: re-decision failed", slog.String("flow", f.id), slog.Any("error", err))
		}
		f.cancel(errRevoked)
		return false
	}
	if !g.stillAllowed(current, v) {
		f.cancel(errRevoked)
		return false
	}
	g.confirmed(f, generation, v)
	current.generation = generation
	current.verdict.Revalidate = v.Revalidate
	return true
}

func (g *Gateway) stillAllowed(current *decision, v Verdict) bool {
	switch {
	case !v.Allow:
		return false
	case current.op.Protocol == ProtocolConnect:
		// An inspected connection stays one: each request in it is decided.
		// A tunnel cannot start to inspect.
		return !current.tunnel || g.stillExcepted(current.op) && g.tunnels(current.op, v) && tunnelCarries(v)
	case current.op.Protocol == ProtocolWebSocket && (!v.Upgrade || v.MaxBody != 0 || v.MaxResponse != 0):
		return false
	}
	if !v.RequestHeaders.equal(current.verdict.RequestHeaders) ||
		!v.ResponseHeaders.equal(current.verdict.ResponseHeaders) ||
		responseLimit(v) < responseLimit(current.verdict) {
		return false
	}
	return v.Credential == current.verdict.Credential &&
		(current.verdict.Credential != "" || v.KeepClientCredentials || !current.verdict.KeepClientCredentials)
}

// responseLimit is the number of response bytes a Verdict allows.
func responseLimit(v Verdict) int64 {
	switch {
	case v.MaxResponse == 0:
		return math.MaxInt64
	case v.MaxResponse < 0:
		return 0
	}
	return v.MaxResponse
}

// decide calls the Decider once, and gives up after the decide timeout, or at
// deadline, even if the Decider ignores its context.
func (g *Gateway) decide(ctx context.Context, op Operation, first bool, deadline <-chan time.Time) (Verdict, error) {
	if g.decider == nil {
		return Verdict{}, nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	type answer struct {
		verdict Verdict
		err     error
	}
	answered := make(chan answer, 1)
	timeout := g.clock.After(g.decideTimeout)
	go func() {
		// A panic or a runtime.Goexit in the Decider refuses.
		result := answer{err: errNoAnswer}
		defer func() {
			if p := recover(); p != nil {
				result = answer{err: fmt.Errorf("%w (%T)", errPanic, p)}
			}
			answered <- result
		}()
		v, err := g.decider.Decide(ctx, op, first)
		v.Details = maps.Clone(v.Details)
		v.RequestHeaders, v.ResponseHeaders = v.RequestHeaders.clone(), v.ResponseHeaders.clone()
		result = answer{verdict: v, err: err}
	}()
	select {
	case a := <-answered:
		return a.verdict, a.err
	case <-timeout:
		cancel(errTimeout)
		return Verdict{}, errTimeout
	case <-deadline:
		cancel(errTimeout)
		return Verdict{}, errTimeout
	case <-ctx.Done():
		return Verdict{}, fmt.Errorf("gateway: decide: %w", context.Cause(ctx))
	}
}

// authorize decides a new flow. A change of policy between the registration of
// the flow and the answer is decided again with first false, so that an answer
// from the old policy never starts anything.
func (g *Gateway) authorize(f *flow, op Operation) (decision, *refusal) {
	g.describe(f, op)
	generation, _ := g.changes()
	v, err := g.decide(f.ctx, op, true, nil)
	again := op
	again.BodyDigest = nil
	for tries := 0; ; tries++ {
		switch {
		case f.ctx.Err() != nil:
			return decision{}, refusalFor(context.Cause(f.ctx))
		case err != nil:
			g.log.Warn("gateway: decision failed", slog.String("flow", f.id), slog.Any("error", err))
			return decision{}, refuseUndecided()
		case !v.Allow:
			return decision{op: again, verdict: v}, denied(v)
		}
		if g.decided(f, generation, v) {
			break
		}
		if tries == 8 {
			return decision{op: again, verdict: v}, refuseUndecided()
		}
		generation, _ = g.changes()
		v, err = g.decide(f.ctx, again, false, nil)
	}
	return decision{op: again, verdict: v, generation: generation}, nil
}

// run hands a decision to the flow's watcher.
func (f *flow) run(d decision) { f.decided <- d }

// denied is the refusal of a Verdict that does not allow.
func denied(v Verdict) *refusal {
	r := &refusal{status: http.StatusForbidden, code: v.Code, message: v.Reason, details: v.Details}
	if r.code == "" {
		r.code = "denied"
	}
	if r.message == "" {
		r.message = "the request is not allowed"
	}
	return r
}
