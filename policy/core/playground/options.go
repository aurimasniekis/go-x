package playground

import (
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/internal/document"
)

// ErrInvalidOption is returned by New for a bad option.
var ErrInvalidOption = errors.New("playground: invalid option")

// The defaults of the options.
const (
	DefaultTimeout          = 2 * time.Second
	DefaultMaxConcurrent    = 2
	DefaultMaxRequestBytes  = 64 << 10
	DefaultMaxResponseBytes = 1 << 20
	DefaultMaxRules         = 200
	DefaultMaxCases         = 50
)

// DefaultLimits returns the limits policies and inputs of requests are held to,
// much tighter than those of an engine.
func DefaultLimits() policy.Limits {
	return policy.Limits{
		MaxExpressionBytes: 1024,
		MaxExpressionNodes: 200,
		MaxRules:           50,
		MaxSetBytes:        64 << 10,
		MaxSteps:           200_000,
		MaxDepth:           2,
		MaxItems:           100,
		MaxInputDepth:      8,
		MaxString:          1024,
		MaxInputBytes:      16 << 10,
	}
}

type config struct {
	limits      policy.Limits
	clock       func() time.Time
	engine      []policy.Option
	timeout     time.Duration
	concurrent  int
	maxRequest  int
	maxResponse int
	maxRules    int
	maxCases    int
}

// Option configures a Handler.
type Option func(*config) error

// WithObligationType declares an obligation type, as policy.WithObligationType
// does for an engine.
func WithObligationType(name string, schema *policy.Schema, merge policy.Merge) Option {
	return func(c *config) error {
		c.engine = append(c.engine, policy.WithObligationType(name, schema, merge))
		return nil
	}
}

// WithResultType declares a result type, as policy.WithResultType does.
func WithResultType(name string, schema *policy.Schema) Option {
	return func(c *config) error {
		c.engine = append(c.engine, policy.WithResultType(name, schema))
		return nil
	}
}

// WithStandardFunctions enables standard functions, as
// policy.WithStandardFunctions does. They are off by default.
func WithStandardFunctions(names ...string) Option {
	return func(c *config) error {
		c.engine = append(c.engine, policy.WithStandardFunctions(names...))
		return nil
	}
}

// WithLimits changes the limits on policies and inputs. A zero field keeps the
// value of DefaultLimits. Raising them raises what one request can cost.
func WithLimits(l policy.Limits) Option {
	return func(c *config) error {
		for _, f := range []struct{ from, to *int }{
			{&l.MaxExpressionBytes, &c.limits.MaxExpressionBytes},
			{&l.MaxExpressionNodes, &c.limits.MaxExpressionNodes},
			{&l.MaxRules, &c.limits.MaxRules},
			{&l.MaxSetBytes, &c.limits.MaxSetBytes},
			{&l.MaxSteps, &c.limits.MaxSteps},
			{&l.MaxDepth, &c.limits.MaxDepth},
			{&l.MaxItems, &c.limits.MaxItems},
			{&l.MaxInputDepth, &c.limits.MaxInputDepth},
			{&l.MaxString, &c.limits.MaxString},
			{&l.MaxInputBytes, &c.limits.MaxInputBytes},
		} {
			if *f.from != 0 {
				*f.to = *f.from // New has the engine check the range
			}
		}
		return nil
	}
}

// WithClock sets "now" for requests that give none. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		c.clock = now
		return nil
	}
}

func positive(name string, n, most int, set func(*config, int)) Option {
	return func(c *config) error {
		if n <= 0 || n > most {
			return fmt.Errorf("%w: %s must be from 1 to %d", ErrInvalidOption, name, most)
		}
		set(c, n)
		return nil
	}
}

// WithTimeout bounds the work of one request; the default is DefaultTimeout. It
// is checked between rules and cases, so one expression is not interrupted.
func WithTimeout(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return fmt.Errorf("%w: the timeout must be positive", ErrInvalidOption)
		}
		c.timeout = d
		return nil
	}
}

// WithMaxConcurrent bounds the requests worked on at once; further ones get 429.
// The default is DefaultMaxConcurrent.
func WithMaxConcurrent(n int) Option {
	return positive("concurrency", n, 1<<16, func(c *config, n int) { c.concurrent = n })
}

// WithMaxRequestBytes bounds a request body, at most 1 MiB. The default is
// DefaultMaxRequestBytes.
func WithMaxRequestBytes(n int) Option {
	return positive("request bytes", n, document.MaxBytes, func(c *config, n int) { c.maxRequest = n })
}

// WithMaxResponseBytes bounds a response body; a larger answer is refused. The
// default is DefaultMaxResponseBytes. Error answers are not held to it.
func WithMaxResponseBytes(n int) Option {
	return positive("response bytes", n, 1<<26, func(c *config, n int) { c.maxResponse = n })
}

// WithMaxRules bounds the rules and defaults of one set, a policy counting as at
// least one. The default is DefaultMaxRules.
func WithMaxRules(n int) Option {
	return positive("rules", n, 1<<16, func(c *config, n int) { c.maxRules = n })
}

// WithMaxCases bounds the cases of a test or comparison. The default is
// DefaultMaxCases.
func WithMaxCases(n int) Option {
	return positive("cases", n, 1<<16, func(c *config, n int) { c.maxCases = n })
}
