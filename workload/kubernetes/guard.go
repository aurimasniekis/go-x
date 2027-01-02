package kubernetes

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// answer is what code of the caller returned.
type answer[T any] struct {
	value T
	err   error
}

// apart runs code of the caller in a goroutine of its own: it may panic, end
// the goroutine or never return, and none of that reaches whoever waits longer
// than ctx. abandoned reports that it was not waited for or did not return
// normally; err then says which.
func apart[T any](ctx context.Context, f func(context.Context) (T, error)) (value T, abandoned bool, err error) {
	done := make(chan answer[T], 1)
	var failed error
	ended := make(chan struct{})
	go func() {
		returned := false
		defer func() {
			if r := recover(); r != nil {
				failed = errPanicked
				close(ended)
			} else if !returned {
				failed = errGoexit
				close(ended)
			}
		}()
		v, e := f(ctx)
		returned = true
		done <- answer[T]{v, e}
	}()
	select {
	case a := <-done:
		return a.value, false, a.err
	case <-ended:
		return value, true, failed
	case <-ctx.Done():
		return value, true, fmt.Errorf("not waited for: %w", ctx.Err())
	}
}

// networkCalls is how many call timeouts one method of a Network has: it may
// make several calls of the API server.
const networkCalls = 4

// guarded keeps what a [Network] of the application does away from the
// platform: a method that panics or does not return gives an error that
// matches [ErrCaller], and delays nobody who has given up.
type guarded struct {
	p       *Platform
	network Network
}

func guard[T any](ctx context.Context, g guarded, what string, f func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, networkCalls*g.p.callTimeout)
	defer cancel()
	v, abandoned, err := apart(ctx, f)
	if abandoned {
		return v, fmt.Errorf("%w: %s of the network: %w", ErrCaller, what, err)
	}
	return v, err
}

func (g guarded) do(ctx context.Context, what string, f func(context.Context) error) error {
	_, err := guard(ctx, g, what, func(ctx context.Context) (struct{}, error) { return struct{}{}, f(ctx) })
	return err
}

// Name is [Network.Name].
func (g guarded) Name() (name string) {
	defer func() {
		if recover() != nil {
			name = "a network that panics"
		}
	}()
	return g.network.Name()
}

// Capabilities is [Network.Capabilities].
func (g guarded) Capabilities(ctx context.Context) (isolation.Capabilities, error) {
	return guard(ctx, g, "Capabilities", g.network.Capabilities)
}

// Baseline is [Network.Baseline].
func (g guarded) Baseline(ctx context.Context, namespace string) error {
	return g.do(ctx, "Baseline", func(ctx context.Context) error { return g.network.Baseline(ctx, namespace) })
}

// Apply is [Network.Apply].
func (g guarded) Apply(ctx context.Context, r Rules) error {
	r = r.clone()
	return g.do(ctx, "Apply", func(ctx context.Context) error { return g.network.Apply(ctx, r) })
}

// Verify is [Network.Verify].
func (g guarded) Verify(ctx context.Context, r Rules) error {
	r = r.clone()
	return g.do(ctx, "Verify", func(ctx context.Context) error { return g.network.Verify(ctx, r) })
}

// Programmed is [Network.Programmed].
func (g guarded) Programmed(ctx context.Context, r Rules, podUID string) error {
	r = r.clone()
	return g.do(ctx, "Programmed", func(ctx context.Context) error { return g.network.Programmed(ctx, r, podUID) })
}

// Widening is [Network.Widening].
func (g guarded) Widening(ctx context.Context, r Rules) ([]string, error) {
	r = r.clone()
	return guard(ctx, g, "Widening", func(ctx context.Context) ([]string, error) { return g.network.Widening(ctx, r) })
}

// Guard is [Network.Guard].
func (g guarded) Guard(ctx context.Context, r Rules, control Peer) error {
	r = r.clone()
	return g.do(ctx, "Guard", func(ctx context.Context) error { return g.network.Guard(ctx, r, control) })
}

// Exposed is [Network.Exposed].
func (g guarded) Exposed(ctx context.Context, r Rules) ([]string, error) {
	r = r.clone()
	return guard(ctx, g, "Exposed", func(ctx context.Context) ([]string, error) { return g.network.Exposed(ctx, r) })
}

// Watch lasts as long as ctx, so it has no time of its own.
func (g guarded) Watch(ctx context.Context, r Rules, changed func()) error {
	r = r.clone()
	_, abandoned, err := apart(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, g.network.Watch(ctx, r, changed)
	})
	if abandoned {
		return fmt.Errorf("%w: Watch of the network: %w", ErrCaller, err)
	}
	return err
}

// Remove is [Network.Remove].
func (g guarded) Remove(ctx context.Context, r Rules) error {
	r = r.clone()
	return g.do(ctx, "Remove", func(ctx context.Context) error { return g.network.Remove(ctx, r) })
}

var _ Network = guarded{}
