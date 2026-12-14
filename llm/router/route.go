package router

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/llm/core"
)

// attemptFunc makes one call to a candidate. committed reports that a
// stream had delivered content; err is nil on success.
type attemptFunc func(ctx context.Context, c *Candidate, req *core.Request) (committed bool, err error)

// failure is what the router knows about an attempt's error.
type failure struct {
	err       error
	kind      core.ErrorKind
	known     bool // a classified error
	executed  bool // the provider may have processed the request
	retryWait time.Duration
}

func classify(err error) failure {
	f := failure{err: err, executed: true}
	if ce, ok := errors.AsType[*core.Error](err); ok {
		f.kind, f.known, f.executed, f.retryWait = ce.Kind, true, ce.Executed, ce.RetryAfter
		return f
	}
	if errors.Is(err, ErrNoCandidates) {
		// A nested router that tried nothing: nothing was executed, so
		// an outer router may fail over.
		f.kind, f.known, f.executed = core.ErrorKindUnsupported, true, false
		return f
	}
	if _, ok := errors.AsType[*core.LossError](err); ok {
		f.kind, f.known, f.executed = core.ErrorKindUnsupported, true, false
	}
	return f
}

// replayable reports whether a failure may be replayed at all.
func (r *Router) replayable(f failure) bool {
	return f.known && (!f.executed || r.retry.RetryAmbiguous)
}

func (r *Router) retryable(f failure) bool {
	if !r.replayable(f) {
		return false
	}
	switch f.kind {
	case core.ErrorKindRateLimited, core.ErrorKindOverloaded, core.ErrorKindUpstream,
		core.ErrorKindNetwork, core.ErrorKindTimeout, core.ErrorKindProtocol:
		return true
	case core.ErrorKindInvalidRequest, core.ErrorKindAuthentication, core.ErrorKindPermission,
		core.ErrorKindNotFound, core.ErrorKindContextLength, core.ErrorKindContentFilter,
		core.ErrorKindQuotaExhausted, core.ErrorKindUnsupported, core.ErrorKindCanceled:
		return false
	}
	return false
}

func (r *Router) failoverAllowed(f failure) bool {
	return r.replayable(f) && r.cfg.failover[f.kind]
}

type outcome uint8

const (
	outcomeOK outcome = iota
	outcomeFailed
	outcomeSkipped
	outcomeStopped
)

type tryResult struct {
	outcome  outcome
	err      error
	failover bool
}

// route runs a request through the candidates. stopped reports that a
// stream consumer ended the iteration; the error is then nil.
func (r *Router) route(ctx context.Context, req *core.Request, streaming bool, att attemptFunc) (stopped bool, err error) {
	if req == nil {
		return false, &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: r.cfg.name, Message: "nil request"}
	}
	dec := &Decision{}
	defer func() {
		if r.cfg.observer != nil {
			r.cfg.observer(*dec)
		}
	}()
	plan, coolErr := r.plan(req, streaming, dec)

	var last error
	for i, c := range plan {
		before := len(dec.Tried)
		res := r.try(ctx, c, req, att, dec)
		switch res.outcome {
		case outcomeOK:
			return false, nil
		case outcomeStopped:
			return true, nil
		case outcomeSkipped:
			continue
		case outcomeFailed:
		}
		last = res.err
		more := i < len(plan)-1
		next := NextReturn
		if res.failover && more {
			next = NextFailover
		}
		if len(dec.Tried) > before {
			dec.Tried[len(dec.Tried)-1].Next = next
		}
		if next == NextReturn {
			return false, &RouteError{Decision: dec, Err: last}
		}
		r.log(ctx, slogWarn, "llm router: failing over", "candidate", c.Name, "error", last)
	}
	if last != nil {
		return false, &RouteError{Decision: dec, Err: last}
	}
	if coolErr == nil {
		coolErr = r.limiterError(dec)
	}
	none := ErrNoCandidates
	if coolErr != nil {
		none = fmt.Errorf("%w: %w", ErrNoCandidates, coolErr)
	}
	return false, &RouteError{Decision: dec, Err: none}
}

// try runs one candidate with retries.
func (r *Router) try(ctx context.Context, c *Candidate, req *core.Request, att attemptFunc, dec *Decision) tryResult {
	creq := *req
	if c.Model != "" {
		creq.Model = c.Model
	}
	var (
		last      error
		lastFail  failure
		committed bool
		stopped   bool
		limited   bool
		waiting   bool
		n         int
	)
	fn := func(ctx context.Context) error {
		waiting = false
		if lim := r.cfg.limiter; lim != nil {
			if ok, in := lim.Allow(c.Name, r.cfg.clock.Now()); !ok {
				if n == 0 {
					limited = true
					dec.Skipped = append(dec.Skipped, Skip{
						Candidate: c.Name, Reason: SkipLimiter,
						Detail: "rate limit reached", Until: untilAfter(r.cfg.clock.Now(), in),
					})
					return backoff.Permanent(ErrNoCandidates)
				}
				dec.Notes = append(dec.Notes, c.Name+": rate limit reached, not retrying")
				return backoff.Permanent(last)
			}
		}
		n++
		started := r.cfg.clock.Now()
		var err error
		committed, err = att(ctx, c, &creq)
		a := Attempt{
			Candidate: c.Name, Provider: c.Provider.Name(), Model: creq.Model, Number: n, Started: started,
			Duration: r.cfg.clock.Now().Sub(started), Err: err, Committed: committed,
		}
		if err == nil {
			a.Next = NextDone
			dec.Tried = append(dec.Tried, a)
			return nil
		}
		last, lastFail = err, classify(err)
		a.Ambiguous = lastFail.executed
		dec.Tried = append(dec.Tried, a)
		switch {
		case errors.Is(err, errConsumerStopped):
			stopped = true
			dec.Tried[len(dec.Tried)-1].Next = NextReturn
			return backoff.Permanent(err)
		case ctx.Err() != nil, committed, !r.retryable(lastFail):
			return backoff.Permanent(err)
		case lastFail.retryWait > r.retry.MaxRetryAfter:
			dec.Notes = append(dec.Notes, fmt.Sprintf("%s: Retry-After %v exceeds %v, not retrying", c.Name,
				lastFail.retryWait, r.retry.MaxRetryAfter))
			return backoff.Permanent(err)
		case lastFail.retryWait > 0:
			return backoff.RetryAfter(err, lastFail.retryWait)
		}
		return err
	}
	berr := backoff.Retry(ctx, r.retry.Backoff, fn,
		backoff.WithMaxAttempts(r.retry.MaxAttempts),
		backoff.WithMaxRequestedDelay(r.retry.MaxRetryAfter),
		backoff.WithAfter(r.cfg.clock.After),
		backoff.WithRand(r.rand),
		backoff.WithOnRetry(func(_ int, _ error, wait time.Duration) {
			waiting = true
			a := &dec.Tried[len(dec.Tried)-1]
			a.Next, a.Wait = NextRetry, wait
			r.log(ctx, slogDebug, "llm router: retrying", "candidate", c.Name, "wait", wait, "error", a.Err)
		}),
	)
	switch {
	case berr == nil:
		r.clearCooldown(c.Name)
		return tryResult{outcome: outcomeOK}
	case limited:
		return tryResult{outcome: outcomeSkipped}
	case stopped:
		return tryResult{outcome: outcomeStopped}
	}
	if ctx.Err() != nil && (waiting || last == nil) {
		// The context ended while waiting to retry: report that, not the
		// failure being retried.
		return tryResult{outcome: outcomeFailed, err: r.ctxError(ctx, "stopped while waiting to retry "+c.Name)}
	}
	if ctx.Err() == nil {
		r.startCooldown(ctx, c.Name, lastFail)
	}
	return tryResult{
		outcome: outcomeFailed, err: last,
		failover: ctx.Err() == nil && !committed && r.failoverAllowed(lastFail),
	}
}

// limiterError describes a call that every candidate's limiter denied, so
// callers and outer routers see when to try again.
func (r *Router) limiterError(dec *Decision) *core.Error {
	now := r.cfg.clock.Now()
	var wait time.Duration
	found := false
	for _, s := range dec.Skipped {
		if s.Reason != SkipLimiter {
			continue
		}
		w := s.Until.Sub(now)
		if s.Until.IsZero() {
			w = 0
		}
		if !found || w < wait {
			wait, found = w, true
		}
	}
	if !found {
		return nil
	}
	return &core.Error{Kind: core.ErrorKindRateLimited, Provider: r.cfg.name, Message: "rate limit reached", RetryAfter: max(wait, 0)}
}

func untilAfter(now time.Time, d time.Duration) time.Time {
	if d <= 0 {
		return time.Time{}
	}
	return now.Add(d)
}

// startCooldown puts a candidate whose attempts failed into a cooldown, if
// the failure points at the candidate.
func (r *Router) startCooldown(ctx context.Context, name string, f failure) {
	if r.cfg.cooldown.Disabled || !f.known {
		return
	}
	var d time.Duration
	switch f.kind {
	case core.ErrorKindRateLimited, core.ErrorKindOverloaded, core.ErrorKindUpstream,
		core.ErrorKindNetwork, core.ErrorKindTimeout:
		d = r.cool.Default
	case core.ErrorKindAuthentication, core.ErrorKindPermission, core.ErrorKindQuotaExhausted:
		d = r.cool.Persistent
	case core.ErrorKindInvalidRequest, core.ErrorKindNotFound, core.ErrorKindContextLength,
		core.ErrorKindContentFilter, core.ErrorKindUnsupported, core.ErrorKindCanceled, core.ErrorKindProtocol:
		return
	}
	if f.retryWait > 0 {
		d = f.retryWait
	}
	d = min(d, r.cool.Max)
	ce, _ := errors.AsType[*core.Error](f.err)
	if ce == nil {
		return
	}
	cp := *ce
	cp.Executed = false
	r.mu.Lock()
	until := r.cfg.clock.Now().Add(d)
	if old, ok := r.cooling[name]; ok && old.until.After(until) {
		// Never shorten a running cooldown, such as a persistent one.
		until, cp = old.until, *old.err
	}
	r.cooling[name] = cooldown{until: until, err: &cp}
	r.mu.Unlock()
	r.log(ctx, slogWarn, "llm router: candidate cooling down", "candidate", name, "for", d, "kind", f.kind)
}

func (r *Router) clearCooldown(name string) {
	r.mu.Lock()
	delete(r.cooling, name)
	r.mu.Unlock()
}

// plan filters and orders the candidates for a request.
func (r *Router) plan(req *core.Request, streaming bool, dec *Decision) ([]*Candidate, *core.Error) {
	required := core.Requirements(req)
	if streaming {
		required.Streaming = core.Yes
	}
	now := r.cfg.clock.Now()
	var eligible []*Candidate
	var coolErr *core.Error
	var coolUntil time.Time
	for i := range r.cands {
		c := &r.cands[i]
		missing, unknown := c.Capabilities.Missing(required)
		if len(missing) > 0 {
			dec.Skipped = append(dec.Skipped, Skip{
				Candidate: c.Name, Reason: SkipCapability,
				Detail: "lacks " + strings.Join(missing, ", "),
			})
			continue
		}
		if len(unknown) > 0 && c.Capabilities != (core.Capabilities{}) {
			dec.Notes = append(dec.Notes, fmt.Sprintf("%s: capabilities not confirmed: %s", c.Name, strings.Join(unknown, ", ")))
		}
		if h := r.cfg.health; h != nil {
			if st := h.Health(c.Name); st.Unavailable && (st.Until.IsZero() || st.Until.After(now)) {
				dec.Skipped = append(dec.Skipped, Skip{Candidate: c.Name, Reason: SkipHealth, Detail: st.Reason, Until: st.Until})
				continue
			}
		}
		r.mu.Lock()
		cd, cooling := r.cooling[c.Name]
		r.mu.Unlock()
		if cooling && cd.until.After(now) {
			dec.Skipped = append(dec.Skipped, Skip{
				Candidate: c.Name, Reason: SkipCooldown, Until: cd.until,
				Detail: "after " + cd.err.Error(),
			})
			if coolErr == nil || cd.until.Before(coolUntil) {
				ce := *cd.err
				ce.RetryAfter = cd.until.Sub(now)
				coolErr, coolUntil = &ce, cd.until
			}
			continue
		}
		eligible = append(eligible, c)
	}
	ordered := r.order(req, eligible, dec)
	dec.Order = names(ordered)
	return ordered, coolErr
}

// order applies the selector, or priority groups and the strategy.
func (r *Router) order(req *core.Request, eligible []*Candidate, dec *Decision) []*Candidate {
	if len(eligible) == 0 {
		return nil
	}
	if sel := r.cfg.selector; sel != nil {
		vals := make([]Candidate, len(eligible))
		byName := make(map[string]*Candidate, len(eligible))
		seen := make(map[string]bool, len(eligible))
		for i, c := range eligible {
			vals[i] = *c
			byName[c.Name] = c
		}
		var out []*Candidate
		for _, v := range sel(req, vals) {
			if seen[v.Name] {
				dec.Notes = append(dec.Notes, fmt.Sprintf("selector returned duplicate candidate %q", v.Name))
				continue
			}
			c, ok := byName[v.Name]
			if !ok {
				dec.Notes = append(dec.Notes, fmt.Sprintf("selector returned unknown candidate %q", v.Name))
				continue
			}
			seen[v.Name] = true
			delete(byName, v.Name)
			out = append(out, c)
		}
		for _, c := range eligible {
			if _, left := byName[c.Name]; left {
				dec.Skipped = append(dec.Skipped, Skip{Candidate: c.Name, Reason: SkipSelector})
			}
		}
		return out
	}
	sorted := slices.Clone(eligible)
	slices.SortStableFunc(sorted, func(a, b *Candidate) int { return a.Priority - b.Priority })
	if r.cfg.strategy == Ordered {
		return sorted
	}
	r.mu.Lock()
	turn := r.rr
	r.rr++
	r.mu.Unlock()
	var out []*Candidate
	for lo := 0; lo < len(sorted); {
		hi := lo + 1
		for hi < len(sorted) && sorted[hi].Priority == sorted[lo].Priority {
			hi++
		}
		out = append(out, r.applyStrategy(req, sorted[lo:hi], turn)...)
		lo = hi
	}
	return out
}

func (r *Router) applyStrategy(req *core.Request, group []*Candidate, turn uint64) []*Candidate {
	g := slices.Clone(group)
	switch r.cfg.strategy {
	case Ordered:
	case RoundRobin:
		k := int(turn % uint64(len(g)))
		g = append(g[k:], g[:k]...)
	case Weighted:
		out := make([]*Candidate, 0, len(g))
		for len(g) > 0 {
			total := 0
			for _, c := range g {
				total += c.Weight
			}
			pick := r.rand() * float64(total)
			idx := len(g) - 1
			for i, c := range g {
				if pick < float64(c.Weight) {
					idx = i
					break
				}
				pick -= float64(c.Weight)
			}
			out = append(out, g[idx])
			g = slices.Delete(g, idx, idx+1)
		}
		g = out
	case Cheapest:
		usage := estimateUsage(req)
		cost := make(map[*Candidate]int64, len(g))
		for _, c := range g {
			cost[c] = -1
			if c.Pricing != nil {
				if v, err := c.Pricing.Cost(usage); err == nil {
					cost[c] = v.Amount
				}
			}
		}
		slices.SortStableFunc(g, func(a, b *Candidate) int {
			ca, cb := cost[a], cost[b]
			switch {
			case ca < 0 && cb < 0:
				return 0
			case ca < 0:
				return 1
			case cb < 0:
				return -1
			}
			return int(min(max(ca-cb, -1), 1))
		})
	}
	return g
}

// estimateUsage guesses the tokens of a request for [Cheapest].
func estimateUsage(req *core.Request) core.Usage {
	bytes := 0
	count := func(parts []core.Part) {
		for _, p := range parts {
			bytes += len(p.Text)
			if p.ToolResult != nil {
				for _, q := range p.ToolResult.Content {
					bytes += len(q.Text)
				}
			}
		}
	}
	count(req.System)
	for _, m := range req.Messages {
		count(m.Parts)
	}
	out := int64(1024)
	if req.MaxOutputTokens != nil {
		out = int64(*req.MaxOutputTokens)
	}
	return core.Usage{Input: core.Int64(int64(bytes/4 + 1)), Output: core.Int64(out)}
}
