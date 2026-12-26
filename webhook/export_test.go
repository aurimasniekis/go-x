package webhook

import (
	"context"
	"net"
	"net/http"
	"time"
)

// Drain sends everything that is due, one delivery at a time, and returns how
// many sends it made.
func (h *Hooks) Drain(ctx context.Context) (int, error) {
	for n := 0; ; n++ {
		c, ok, err := h.claim(ctx, nil)
		if err != nil || !ok {
			return n, err
		}
		h.deliver(ctx, c)
	}
}

// ClaimOne claims the next delivery and returns a function that sends it, for
// playing a slow or dead sender.
func (h *Hooks) ClaimOne(ctx context.Context) (deliver func(), ok bool, err error) {
	c, ok, err := h.claim(ctx, nil)
	return func() { h.deliver(ctx, c) }, ok, err
}

// UseResolver makes h resolve names with r, checking addresses as the policy
// does.
func (h *Hooks) UseResolver(r *net.Resolver) {
	d := &net.Dialer{Timeout: time.Second, Resolver: r, Control: h.policy.DialControl()}
	h.client = &http.Client{Transport: &http.Transport{DialContext: d.DialContext}, Timeout: h.cfg.timeout}
}
