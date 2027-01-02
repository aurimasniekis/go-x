package docker

import (
	"context"
	"errors"
	"fmt"
)

// errCallback reports that code of the caller panicked or ended its
// goroutine.
var errCallback = errors.New("docker: the caller's code panicked or did not return")

// bounded runs code of the caller and does not wait for it longer than ctx
// lasts: it may ignore its own context, block, panic or call runtime.Goexit.
// The code then runs on by itself; abandoned, if not nil, gets what it still
// returns.
func bounded[T any](ctx context.Context, call func() (T, error), abandoned func(T)) (T, error) {
	type result struct {
		value T
		err   error
	}
	done, gaveUp := make(chan result), make(chan struct{})
	go func() {
		r := result{err: errCallback}
		defer func() {
			_ = recover() // r.err says so
			select {
			case done <- r:
			case <-gaveUp:
				if r.err == nil && abandoned != nil {
					abandoned(r.value)
				}
			}
		}()
		r.value, r.err = call()
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		close(gaveUp)
		var zero T
		return zero, fmt.Errorf("docker: %w", ctx.Err())
	}
}
