package main

import (
	"net/http"
	"sync"
	"time"
)

// requests counts the requests of a handler that are running, so that a
// shutdown can wait for them: closing an http.Server closes the connections,
// not the handlers. The zero value is ready.
type requests struct {
	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
}

// track returns next with its requests counted. After wait it refuses them.
func (q *requests) track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		q.running.Add(1)
		q.mu.Unlock()
		defer q.running.Done()
		next.ServeHTTP(w, r)
	})
}

// wait refuses new requests and waits for the running ones, for at most limit.
// It reports whether all of them have ended.
func (q *requests) wait(limit time.Duration) bool {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	done := make(chan struct{})
	// It stays behind only with a request that does.
	go func() {
		q.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}
