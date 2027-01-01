package gateway

import (
	"net"
	"testing"
)

// A flow that registers after Shutdown has cut what was open is refused.
func TestNoFlowOpensAfterShutdownCut(t *testing.T) {
	t.Parallel()
	g, err := New()
	if err != nil {
		t.Fatal(err)
	}
	g.forced = true
	f, ref := g.open(t.Context(), Identity{ID: "a"}, g.beginAttempt())
	if f != nil || ref == nil || ref.code != "shutting_down" {
		t.Errorf("open: %v, %+v", f, ref)
	}
	if g.maxAuthenticating != 256 {
		t.Errorf("default of WithMaxAuthenticating: %d", g.maxAuthenticating)
	}
}

// wrapped is a connection inside another, as a TLS one is.
type wrapped struct {
	net.Conn
	under *lingering
}

func (w wrapped) NetConn() net.Conn { return w.under }

type lingering struct {
	net.Conn
	linger int
	closed bool
}

func (l *lingering) SetLinger(seconds int) error { l.linger = seconds; return nil }
func (l *lingering) Close() error                { l.closed = true; return nil }

func TestAbortResetsTheConnectionUnderneath(t *testing.T) {
	t.Parallel()
	under := &lingering{linger: -1}
	abort(wrapped{under: under})
	if under.linger != 0 || !under.closed {
		t.Errorf("%+v", under)
	}
}
