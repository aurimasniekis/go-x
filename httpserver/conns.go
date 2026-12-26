package httpserver

import (
	"net"
	"net/http"
	"sync"
)

// connTracker follows the connections of one server that are still in
// [http.StateNew] and closes them once draining starts.
//
// net/http reports a connection as new until it has read a whole request
// header, and after Shutdown begins it drops a request whose header completes,
// so no new connection has a request that would still be served.
type connTracker struct {
	mu       sync.Mutex
	fresh    map[net.Conn]struct{}
	draining bool
}

// install chains the tracker into srv's ConnState hook.
func (t *connTracker) install(srv *http.Server) {
	state := srv.ConnState
	srv.ConnState = func(c net.Conn, s http.ConnState) {
		late := t.track(c, s)
		if state != nil {
			state(c, s)
		}
		if late {
			_ = c.Close()
		}
	}
}

// track records c's new state and reports whether c must be closed because it
// arrived after draining started.
func (t *connTracker) track(c net.Conn, s http.ConnState) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s != http.StateNew {
		delete(t.fresh, c)
		return false
	}
	if t.draining {
		return true
	}
	if t.fresh == nil {
		t.fresh = make(map[net.Conn]struct{})
	}
	t.fresh[c] = struct{}{}
	return false
}

// drain closes the new connections and makes
// track report every later one.
func (t *connTracker) drain() {
	t.mu.Lock()
	t.draining = true
	fresh := make([]net.Conn, 0, len(t.fresh))
	for c := range t.fresh {
		fresh = append(fresh, c)
	}
	t.mu.Unlock()
	for _, c := range fresh {
		_ = c.Close() // net/http then reports StateClosed
	}
}
