package ratelimit

import (
	"context"
	"fmt"
	"sync"
)

// Locks is a set of mutexes, one per key, created on demand and dropped
// when no one holds or waits for them, so memory stays proportional to the
// keys in use. Use it to serialize work on one key within a process, for
// example to run parallel logins for one account one after another
// instead of having [Backoff.Attempt] refuse all but the first. It is an
// optimization only: [Backoff.Attempt] bounds parallel guesses without it.
//
// Locks is safe for concurrent use and must not be copied after first use.
// The zero Locks is ready to use.
type Locks struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	ch   chan struct{}
	refs int
}

// Lock waits until it holds the lock for key and returns the function that
// releases it. Calling unlock more than once has no further effect. If ctx
// is done first, Lock gives up and returns the context's error, wrapped.
func (l *Locks) Lock(ctx context.Context, key string) (unlock func(), err error) {
	l.mu.Lock()
	if l.m == nil {
		l.m = make(map[string]*keyLock)
	}
	e, ok := l.m[key]
	if !ok {
		e = &keyLock{ch: make(chan struct{}, 1)}
		l.m[key] = e
	}
	e.refs++
	l.mu.Unlock()

	select {
	case e.ch <- struct{}{}:
	case <-ctx.Done():
		l.release(key, e)
		return nil, fmt.Errorf("ratelimit: lock: %w", ctx.Err())
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-e.ch
			l.release(key, e)
		})
	}, nil
}

func (l *Locks) release(key string, e *keyLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e.refs--
	if e.refs == 0 {
		delete(l.m, key)
	}
}
