package webhook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// policyFailed is the error class of an attempt that could not get its network
// policy.
const policyFailed = "network policy unavailable"

var errPolicyPanic = errors.New("network policy function panicked")

// lookupPolicy returns the policy that is in force: the one given to New, or
// what the function of WithNetworkPolicy returns. It turns a panic of the
// function into an error.
func (h *Hooks) lookupPolicy(ctx context.Context) (p netpolicy.Policy, err error) {
	if h.cfg.netPolicy == nil {
		return h.policy, nil
	}
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: %v", errPolicyPanic, v)
		}
	}()
	return h.cfg.netPolicy(ctx)
}

// sendPolicy is lookupPolicy for an attempt. It returns when ctx ends even if
// the function has not, so that the attempt cannot outlive its lease.
func (h *Hooks) sendPolicy(ctx context.Context) (netpolicy.Policy, error) {
	if h.cfg.netPolicy == nil {
		return h.policy, nil
	}
	type result struct {
		p   netpolicy.Policy
		err error
	}
	done := make(chan result, 1) // never blocks a function that returns late
	go func() {
		p, err := h.lookupPolicy(ctx)
		done <- result{p, err}
	}()
	select {
	case r := <-done:
		return r.p, r.err
	case <-ctx.Done():
		return netpolicy.Policy{}, fmt.Errorf("network policy function: %w", ctx.Err())
	}
}

// clientFor returns the client of one attempt and a function to call after it.
// Without WithNetworkPolicy it is the client made by New. With it, the client
// is new and keeps no connection: a policy holds functions, so two cannot be
// compared, and a kept connection is not checked against the policy again.
func (h *Hooks) clientFor(p netpolicy.Policy, timeout time.Duration) (*http.Client, func()) {
	if h.cfg.netPolicy == nil {
		return h.client, func() {}
	}
	c := p.Client(timeout)
	t := c.Transport.(*http.Transport) //nolint:errcheck,forcetypeassert // Policy.Client always makes one
	t.DisableKeepAlives = true
	return c, t.CloseIdleConnections
}
