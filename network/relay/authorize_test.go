package relay_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

// The authorizer has less time than the handshake, and a yes that comes later
// is not heard.
func TestAuthorizerHasItsOwnTimeout(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	for name, tt := range map[string]struct {
		opts []relay.ListenerOption
		want time.Duration
	}{
		"default": {nil, 3 * time.Second},
		"option":  {[]relay.ListenerOption{relay.WithAuthorizeTimeout(time.Second)}, time.Second},
		"never longer than the handshake": {[]relay.ListenerOption{
			relay.WithAuthorizeTimeout(time.Hour), relay.WithHandshakeTimeout(2 * time.Second),
		}, 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var took time.Duration
				returned := make(chan struct{})
				opts := append([]relay.ListenerOption{relay.WithAuthorizer(
					func(ctx context.Context, _ string, _ relay.Service, _ netip.AddrPort) error {
						defer close(returned)
						start := time.Now()
						<-ctx.Done()
						took = time.Since(start)
						return nil // too late
					})}, tt.opts...)
				l, inner, stop := memoryGateway(t, server, opts...)
				defer stop()
				accepted := waitingAccept(l.Service(relay.TCP))
				workload, stopRelay := memoryRelay(t, relay.ClientConfig{
					TLS: client,
					Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
						return inner.dial(ctx)
					},
				})
				defer stopRelay()
				c := connect(t, workload)
				<-returned
				closedAfter(c)
				synctest.Wait()
				if took != tt.want {
					t.Errorf("the authorizer had %s, want %s", took, tt.want)
				}
				select {
				case <-accepted:
					t.Error("the stream was delivered")
				default:
				}
			})
		})
	}
}

// With a slow authorizer a busy workload holds no more of the pending places
// than its relay opens streams at once: the relay does not give one up while
// the authorizer is still busy with it.
func TestBusyRelayHoldsNoMorePlacesThanItOpens(t *testing.T) {
	t.Parallel()
	server, client := pki(t)
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		now, most := 0, 0
		_, inner, stop := memoryGateway(t, server, relay.WithAuthorizer(
			func(ctx context.Context, _ string, _ relay.Service, _ netip.AddrPort) error {
				mu.Lock()
				now++
				most = max(most, now)
				mu.Unlock()
				<-ctx.Done()
				mu.Lock()
				now--
				mu.Unlock()
				return errors.New("no")
			}))
		defer stop()
		workload, stopRelay := memoryRelay(t, relay.ClientConfig{
			TLS: client, MaxOpening: 2,
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return inner.dial(ctx)
			},
		})
		defer stopRelay()
		var wg sync.WaitGroup
		for range 300 {
			c := connect(t, workload)
			wg.Go(func() { closedAfter(c) })
			time.Sleep(100 * time.Millisecond)
		}
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		if most != 2 {
			t.Errorf("%d places held at once, want 2", most)
		}
	})
}
