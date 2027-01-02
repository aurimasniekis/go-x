package gateway

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
)

// cutClient is the client of an upgraded connection. It says nothing, and
// records whether it was told that the other side has finished.
type cutClient struct {
	net.Conn
	closed, handled func()
	gone            <-chan struct{}
	halfClosed      bool
}

func (c *cutClient) Read([]byte) (int, error) {
	<-c.gone
	return 0, net.ErrClosed
}

func (c *cutClient) CloseWrite() error {
	c.halfClosed = true
	c.handled()
	return nil
}

func (c *cutClient) Close() error {
	c.closed()
	c.handled()
	return nil
}

// endingUpstream reads as finished once it is closed, as a TLS connection can,
// and does not let the cut go on before that end was acted on.
type endingUpstream struct {
	once    sync.Once
	closed  chan struct{}
	handled <-chan struct{}
}

func (u *endingUpstream) Read([]byte) (int, error) {
	<-u.closed
	return 0, io.EOF
}

func (u *endingUpstream) Write(p []byte) (int, error) { return len(p), nil }

func (u *endingUpstream) Close() error {
	first := false
	u.once.Do(func() { first = true })
	if first {
		close(u.closed)
		<-u.handled
	}
	return nil
}

// The upstream of a flow that is cut goes first. The end read from it must not
// be passed on to the client, which would take it for a finished connection.
func TestACutIsNotPassedOnAsAnEnd(t *testing.T) {
	t.Parallel()
	g, err := New()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errRevoked)
	gone, handled := make(chan struct{}), make(chan struct{})
	client := &cutClient{
		closed:  sync.OnceFunc(func() { close(gone) }),
		handled: sync.OnceFunc(func() { close(handled) }),
		gone:    gone,
	}
	upstream := &endingUpstream{closed: make(chan struct{}), handled: handled}
	_, _, code := g.splice(&flow{ctx: ctx, cancel: cancel}, client, upstream, nil)
	if client.halfClosed || code != "revoked" {
		t.Errorf("half closed %v, code %q", client.halfClosed, code)
	}
}
