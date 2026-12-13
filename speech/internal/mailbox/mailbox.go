// Package mailbox is a bounded, single-consumer queue with a terminal state
// and optional coalescing of the newest item, used for event streams.
package mailbox

import (
	"context"
	"fmt"
	"sync"
)

// Box is a queue of at most Cap items. Producers block while it is full
// unless the new item merges into the last one. One consumer pops items;
// after Close the remaining items are still delivered, then the terminal
// error. A Box is safe for concurrent use; the zero value is not usable,
// create one with New.
type Box[T any] struct {
	mu     sync.Mutex
	items  []T
	limit  int
	closed bool
	err    error
	wake   chan struct{} // closed and replaced on every change
}

// New returns a Box that holds at most limit items (at least one).
func New[T any](limit int) *Box[T] {
	return &Box[T]{limit: max(limit, 1), wake: make(chan struct{})}
}

// broadcast wakes every waiter. The caller holds b.mu.
func (b *Box[T]) broadcast() {
	close(b.wake)
	b.wake = make(chan struct{})
}

// Push appends v, first offering it to merge together with the last queued
// item: when merge reports true the last item was updated in place and v is
// absorbed. A nil merge never merges. Push blocks while the queue is full and
// returns false when the Box is closed or ctx ends (v is then dropped).
func (b *Box[T]) Push(ctx context.Context, v T, merge func(last *T, v T) bool) bool {
	for {
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return false
		}
		if n := len(b.items); merge != nil && n > 0 && merge(&b.items[n-1], v) {
			b.broadcast()
			b.mu.Unlock()
			return true
		}
		if len(b.items) < b.limit {
			b.items = append(b.items, v)
			b.broadcast()
			b.mu.Unlock()
			return true
		}
		wake := b.wake
		b.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return false
		}
	}
}

// Offer appends v without blocking and reports whether it was queued; it is
// false when the Box is full or closed.
func (b *Box[T]) Offer(v T) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || len(b.items) >= b.limit {
		return false
	}
	b.items = append(b.items, v)
	b.broadcast()
	return true
}

// Close ends the queue: queued items are still delivered, then Pop reports
// err (nil for a clean end). Only the first Close counts.
func (b *Box[T]) Close(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	b.err = err
	b.broadcast()
}

// Closed reports whether Close was called.
func (b *Box[T]) Closed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

// Pop returns the oldest item. It blocks until one is available, the Box is
// drained after Close (ok false, err the terminal error) or ctx ends (ok
// false, err ctx.Err()).
func (b *Box[T]) Pop(ctx context.Context) (v T, ok bool, err error) {
	for {
		b.mu.Lock()
		if len(b.items) > 0 {
			v = b.items[0]
			var zero T
			b.items[0] = zero
			b.items = b.items[1:]
			b.broadcast()
			b.mu.Unlock()
			return v, true, nil
		}
		if b.closed {
			err = b.err
			b.mu.Unlock()
			return v, false, err
		}
		wake := b.wake
		b.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return v, false, fmt.Errorf("mailbox: %w", ctx.Err())
		}
	}
}
