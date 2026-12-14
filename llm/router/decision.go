package router

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Next says what the router did after an [Attempt].
type Next string

// The values of [Attempt.Next].
const (
	// NextDone: the attempt succeeded.
	NextDone Next = "done"
	// NextRetry: the router waited [Attempt.Wait] and tried the same
	// candidate again.
	NextRetry Next = "retry"
	// NextFailover: the router moved on to the next candidate.
	NextFailover Next = "failover"
	// NextReturn: the router stopped and returned the error: it was not
	// safe or allowed to try anything else, or nothing was left.
	NextReturn Next = "return"
)

// Attempt records one call to a candidate's provider.
type Attempt struct {
	// Candidate is the [Candidate.Name].
	Candidate string
	// Provider is the [core.Provider.Name].
	Provider string
	// Model is the model the request carried.
	Model string
	// Number counts the attempts on this candidate for this request,
	// from 1.
	Number int
	// Started is when the attempt began, by the router's clock.
	Started time.Time
	// Duration is how long the attempt took by the router's clock; for a
	// stream, until it ended or failed.
	Duration time.Duration
	// Err is the attempt's error; nil on success.
	Err error
	// Ambiguous is true when Err says the provider may have processed the
	// request, or is not a classified error.
	Ambiguous bool
	// Committed is true when a stream had already delivered content to
	// the caller, so nothing could be retried.
	Committed bool
	// Next is what the router did afterwards.
	Next Next
	// Wait is the delay before the retry when Next is [NextRetry].
	Wait time.Duration
}

// SkipReason says why a candidate was not tried.
type SkipReason string

// The values of [Skip.Reason].
const (
	// SkipCapability: the candidate lacks a capability the request needs.
	SkipCapability SkipReason = "capability"
	// SkipCooldown: the candidate is cooling down after failures.
	SkipCooldown SkipReason = "cooldown"
	// SkipHealth: the [Health] source reports it unavailable.
	SkipHealth SkipReason = "health"
	// SkipLimiter: the [Limiter] denied a request to it.
	SkipLimiter SkipReason = "limiter"
	// SkipSelector: a [Selector] left it out.
	SkipSelector SkipReason = "selector"
)

// Skip records a candidate that was not tried for a request.
type Skip struct {
	// Candidate is the [Candidate.Name].
	Candidate string
	// Reason is the category.
	Reason SkipReason
	// Detail explains it, for example the missing capabilities.
	Detail string
	// Until is when the candidate may be tried again, if known.
	Until time.Time
}

// Decision explains how a request was routed: the candidates in the order
// they were considered, every attempt, every skipped candidate and
// free-form notes. It is built for one request and not modified once
// handed out.
type Decision struct {
	// Order lists the candidates that were eligible, in the order they
	// would be tried.
	Order []string
	// Tried lists the attempts in order.
	Tried []Attempt
	// Skipped lists the candidates that were not tried.
	Skipped []Skip
	// Notes holds remarks such as unconfirmed capabilities or a
	// Retry-After that was too long to wait for.
	Notes []string
}

// RouteError is the error of a failed call. It wraps the last provider
// error, so errors.Is and errors.As see through it, and carries the
// [Decision]. It is safe to read concurrently.
type RouteError struct {
	// Decision explains the routing that led to the failure.
	Decision *Decision
	// Err is the last error; for [ErrNoCandidates] the sentinel.
	Err error
}

// Error implements error.
func (e *RouteError) Error() string {
	if n := len(e.Decision.Tried); n > 1 {
		return fmt.Sprintf("router: %s (after %d attempts)", e.Err, n)
	}
	if msg := e.Err.Error(); strings.HasPrefix(msg, "router: ") {
		return msg
	}
	return "router: " + e.Err.Error()
}

// Unwrap returns the wrapped error.
func (e *RouteError) Unwrap() error { return e.Err }

// DecisionOf returns the [Decision] carried by err or by an error it
// wraps, and whether there was one.
func DecisionOf(err error) (*Decision, bool) {
	if re, ok := errors.AsType[*RouteError](err); ok && re.Decision != nil {
		return re.Decision, true
	}
	return nil, false
}
