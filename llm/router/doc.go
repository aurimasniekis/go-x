// Package router serves LLM requests from several providers: it retries
// transient failures, fails over to the next candidate only when that is
// safe, filters candidates by what a request needs, keeps health and
// cooldowns, limits request rates and explains every choice it made.
//
// # Overview
//
// A [Router] holds an ordered set of [Candidate] values (a [core.Provider]
// plus a model, declared capabilities, optional pricing, priority and
// weight) and is itself a [core.Provider], so it drops in wherever a single
// provider is used and routers can be nested. [Retry] wraps one provider
// with retries only.
//
// For each request the router:
//
//  1. drops candidates that lack a required capability ([core.Requirements]
//     against [Candidate.Capabilities]; unknown capabilities are kept, with
//     a note), that are cooling down, or that a [Health] source reports
//     unavailable;
//  2. orders the rest by priority and a [Strategy] (or a custom
//     [Selector]);
//  3. tries the first candidate, retrying transient failures with
//     exponential backoff that honors the provider's Retry-After
//     ([RetryPolicy]), and moves on to the next candidate on the failures
//     [WithFailover] allows;
//  4. puts a failing candidate into a cooldown ([CooldownPolicy]) and
//     records everything in a [Decision].
//
// # Safety rules
//
// An attempt whose failure is ambiguous (the [core.Error] has Executed
// set: the provider may have processed the request) is never replayed,
// neither on the same candidate nor on another one, unless
// [RetryPolicy.RetryAmbiguous] is set. Errors that are not a [*core.Error]
// are treated as ambiguous. A stream is retried or failed over only before
// its first content event (a part start, delta or stop); the start and
// usage events seen before that are held back and dropped with the failed
// attempt. Once content has reached the caller, a failure is passed on as
// it is.
//
// # Errors and decisions
//
// A failed call returns a [*RouteError] that wraps the last provider error
// (so errors.Is(err, core.ErrRateLimited) and errors.As to [*core.Error]
// work) and carries the [Decision]; use [DecisionOf]. When no candidate can
// be tried the error matches [ErrNoCandidates]. [WithObserver] sees the
// [Decision] of every call, successful or not.
//
// # Zero values and concurrency
//
// The zero [RetryPolicy], [CooldownPolicy] and [Status] are ready to use and
// their defaults are documented on the fields. A [Router] is safe for
// concurrent use, as are [TokenBucket] and the [Decision] values handed to
// observers (do not modify them). Time comes from [WithClock] and
// randomness from [WithRand], so tests need no sleeps.
package router
