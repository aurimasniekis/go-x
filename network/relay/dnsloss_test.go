package relay_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/aurimasniekis/go-x/network/relay"
)

// hookedConn lets a test act around one write.
type hookedConn struct {
	net.Conn

	hook *atomic.Pointer[writeHook]
}

type writeHook func(write func() (int, error)) (int, error)

func (c hookedConn) Write(b []byte) (int, error) {
	write := func() (int, error) { return c.Conn.Write(b) }
	if h := c.hook.Swap(nil); h != nil {
		return (*h)(write)
	}
	return write()
}

// A stream that the gateway closes while a query is being written to it costs
// the client nothing: the query goes out again, and is not answered with
// SERVFAIL in between.
func TestDNSStreamLostWhileWriting(t *testing.T) {
	t.Parallel()
	for name, written := range map[string]bool{"write fails": false, "write succeeds": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var hook atomic.Pointer[writeHook]
				l, pc, stop := dnsBubble(t, func(c *relay.ClientConfig) {
					dial := c.Dial
					c.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
						conn, err := dial(ctx, network, address)
						return hookedConn{Conn: conn, hook: &hook}, err
					}
				})
				defer stop()
				pc.in <- dnsQuery(1, 0)
				first, q := queryOn(t, l)
				reply(t, first, q)
				answerFor(t, pc, 1, 0)

				lose := writeHook(func(write func() (int, error)) (n int, err error) {
					if written {
						n, err = write()
					}
					_ = first.Abort()
					synctest.Wait() // the relay has seen the stream end
					if !written {
						n, err = write()
					}
					return n, err
				})
				hook.Store(&lose)
				pc.in <- dnsQuery(2, 0)
				if written {
					nextQuery(t, first)
				}
				second, again := queryOn(t, l)
				reply(t, second, again)
				answerFor(t, pc, 2, 0)
				nothingMore(t, pc)
			})
		})
	}
}
