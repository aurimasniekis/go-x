package credential

import (
	"context"
	"errors"
	"fmt"
	"strconv"
)

// flight is one provider call and everyone waiting for it.
type flight struct {
	done  chan struct{}
	stale string
	m     Material
	err   error

	// The Done and Err of the call's context, which ends after the broker's
	// timeout and when the call returns.
	ended <-chan struct{}
	cause func() error
}

var (
	errExpired     = errors.New("the material has expired")
	errNoReturn    = errors.New("the provider panicked or ended its goroutine")
	errNotReturned = fmt.Errorf("the provider did not return in time: %w", context.DeadlineExceeded)
)

// material returns current material of e, calling its provider at most once at
// a time. The call runs on its own goroutine with its own timeout, so that a
// caller that gives up does not cancel a refresh that may have rotated a token.
func (b *Broker) material(ctx context.Context, e *entry, ref string) (Material, error) {
	unavailable := func(cause error) (Material, error) {
		return Material{}, newError(ErrUnavailable, strconv.Quote(ref), cause)
	}
	expired := false
	for {
		if err := ctx.Err(); err != nil {
			return unavailable(err)
		}
		e.mu.Lock()
		stale := e.refused
		f := e.flight
		if f == nil {
			f = b.start(e, stale) //nolint:contextcheck // shared by all callers, see start
		}
		e.mu.Unlock()

		select {
		case <-f.done:
		case <-ctx.Done():
			return unavailable(ctx.Err())
		case <-f.ended:
			select {
			case <-f.done:
			default:
				if errors.Is(f.cause(), context.DeadlineExceeded) {
					return unavailable(errNotReturned)
				}
				<-f.done
			}
		}
		if f.err != nil {
			return unavailable(f.err)
		}
		v := f.m.Version
		// This call joined a flight that started before the refusal.
		if stale != "" && v == stale && f.stale != stale {
			continue
		}
		if f.m.ExpiresAt.IsZero() || b.clock().Before(f.m.ExpiresAt) {
			return f.m, nil
		}
		// Ask once for a newer one.
		if expired || v == "" || f.stale == v {
			return unavailable(errExpired)
		}
		expired = true
		e.refuse(v)
	}
}

// start begins a flight. The caller holds e.mu.
//
// The call's context is deliberately not derived from a caller's: its result is
// shared, so nothing of one request may reach it.
func (b *Broker) start(e *entry, stale string) *flight {
	fctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	f := &flight{done: make(chan struct{}), stale: stale, err: errNoReturn, ended: fctx.Done(), cause: fctx.Err}
	e.flight = f
	go func() {
		defer func() {
			// A panic would end the process, and its value may hold a secret.
			_ = recover()
			e.mu.Lock()
			if f.err == nil {
				e.current = f.m.Version
				if e.refused != f.m.Version {
					e.refused = ""
				}
			}
			e.flight = nil
			e.mu.Unlock()
			close(f.done)
			cancel()
		}()
		f.m, f.err = e.provider.Material(fctx, stale)
	}()
	return f
}

// isCurrent reports whether version is the one the provider returned last, or
// is unknown.
func (e *entry) isCurrent(version string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return version == "" || version == e.current
}

// refuse marks version as refused, unless a newer one has replaced it.
func (e *entry) refuse(version string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if version != "" && version == e.current {
		e.refused = version
	}
}
