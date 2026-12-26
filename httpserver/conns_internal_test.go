package httpserver

import (
	"net"
	"net/http"
	"testing"
)

func TestConnTrackerClosesLateConnection(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = b.Close() })
	var tracker connTracker
	srv := &http.Server{ReadHeaderTimeout: DefaultReadHeaderTimeout}
	tracker.install(srv)
	tracker.drain()
	srv.ConnState(a, http.StateNew)
	if _, err := a.Write([]byte("x")); err == nil {
		t.Error("a connection accepted while draining should be closed")
	}
}
