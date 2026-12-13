package router

import (
	"github.com/aurimasniekis/go-x/llm/core"
)

// Retry returns a middleware that retries one provider's transient failures
// as p says, without failover, cooldowns or other candidates. The wrapped
// provider keeps the inner provider's name; failed calls return a
// [*RouteError]. Further options (such as [WithClock], [WithLogger] or
// [WithObserver]) are applied after the defaults. It panics when p or an
// option is invalid, a programmer error like a bad regular expression.
func Retry(p RetryPolicy, opts ...Option) core.Middleware {
	return func(inner core.Provider) core.Provider {
		base := []Option{WithName(inner.Name()), WithRetry(p), WithFailover(), WithCooldown(CooldownPolicy{Disabled: true})}
		r, err := New([]Candidate{{Name: inner.Name(), Provider: inner}}, append(base, opts...)...)
		if err != nil {
			panic(err)
		}
		return r
	}
}
