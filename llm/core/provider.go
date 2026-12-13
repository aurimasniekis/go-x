package core

import (
	"context"
	"iter"
	"slices"
)

// Provider is a source of model replies. Implementations (one per wire
// protocol) live in their own modules; applications use the interface so
// they can swap providers, wrap them in routers, or fake them in tests.
//
// Implementations must be safe for concurrent use by multiple goroutines.
// Both methods validate the request ([Request.Validate]) and return
// [*Error] values, possibly wrapped, so callers can branch with errors.Is
// and the Err* sentinels.
type Provider interface {
	// Name identifies the provider in errors and logs, for example
	// "anthropic" or "openrouter".
	Name() string
	// Generate sends req and waits for the complete reply.
	Generate(ctx context.Context, req *Request) (*Response, error)
	// Stream sends req and yields the reply as events (see [EventKind]
	// for the order). A failure is yielded as the error of the last
	// item. Stopping the iteration early cancels the request. Errors
	// found before any event is produced (a bad request, HTTP 401) are
	// yielded as the first item, so a caller can tell a failed start
	// from a broken stream.
	Stream(ctx context.Context, req *Request) iter.Seq2[Event, error]
}

// ModelLister is implemented by providers that can list their models. It
// is optional; check with a type assertion.
type ModelLister interface {
	// Models returns the models the provider offers, with whatever the
	// provider reports about them.
	Models(ctx context.Context) ([]ModelInfo, error)
}

// ModelInfo describes one model. Only ID is always set.
type ModelInfo struct {
	// ID is the identifier to put in [Request.Model].
	ID string `json:"id"`
	// DisplayName is a human-readable name.
	DisplayName string `json:"display_name,omitempty"`
	// Capabilities is what the provider says the model supports;
	// anything unreported is [Unknown].
	Capabilities Capabilities `json:"capabilities"`
	// ContextWindow is the context size in tokens, when reported.
	ContextWindow *int `json:"context_window,omitempty"`
	// MaxOutput is the output limit in tokens, when reported.
	MaxOutput *int `json:"max_output,omitempty"`
	// Pricing is the model's price list, when the provider reports it.
	Pricing *Pricing `json:"pricing,omitempty"`
}

// Middleware wraps a [Provider] to add behavior such as logging or limits.
type Middleware func(Provider) Provider

// Wrap applies middleware to p, the first outermost: Wrap(p, a, b) calls a
// first, then b, then p.
func Wrap(p Provider, mw ...Middleware) Provider {
	for _, m := range slices.Backward(mw) {
		p = m(p)
	}
	return p
}

// GenerateViaStream implements Generate on top of Stream with [Collect],
// for adapters or providers without a separate non-streaming call.
func GenerateViaStream(ctx context.Context, p Provider, req *Request) (*Response, error) {
	return Collect(p.Stream(ctx, req))
}
