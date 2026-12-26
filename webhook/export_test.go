package webhook

import (
	"context"
	"net"
	"net/http"
	"time"
)

// free is the room of a Run that sends nothing yet.
func free() room { return room{extra: true, slow: true} }

// Drain sends everything that is due, one delivery at a time, and returns how
// many sends it made.
func (h *Hooks) Drain(ctx context.Context) (int, error) {
	for n := 0; ; n++ {
		c, ok, err := h.claim(ctx, free())
		if err != nil || !ok {
			return n, err
		}
		h.deliver(ctx, &c)
	}
}

// ClaimOne claims the next delivery and returns a function that sends it, for
// playing a slow or dead sender.
func (h *Hooks) ClaimOne(ctx context.Context) (deliver func(), ok bool, err error) {
	c, ok, err := h.claim(ctx, free())
	return func() { h.deliver(ctx, &c) }, ok, err
}

// ClaimWithRoom claims like a Run with the given room. It returns the pace the
// claim carries.
func (h *Hooks) ClaimWithRoom(ctx context.Context, slow bool) (got string, ok bool, err error) {
	c, ok, err := h.claim(ctx, room{slow: slow})
	return string(c.pace), ok, err
}

// Client returns the client that sends.
func (h *Hooks) Client() *http.Client { return h.client }

// UseResolver makes the client made by New resolve names with r. Only the
// dialer is replaced, by one with the same address check.
func (h *Hooks) UseResolver(r *net.Resolver) {
	d := &net.Dialer{Timeout: time.Second, Resolver: r, Control: h.policy.DialControl()}
	h.client.Transport.(*http.Transport).DialContext = d.DialContext //nolint:errcheck // a panic fails the test
}

// UseTransport replaces the network.
func (h *Hooks) UseTransport(rt http.RoundTripper) { h.client.Transport = rt }
