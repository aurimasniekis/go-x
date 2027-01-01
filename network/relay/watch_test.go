package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// idleListener accepts nothing until it is closed.
type idleListener struct {
	closed chan struct{}
	once   sync.Once
}

func (l *idleListener) Accept() (net.Conn, error) { <-l.closed; return nil, net.ErrClosed }
func (l *idleListener) Close() error              { l.once.Do(func() { close(l.closed) }); return nil }
func (l *idleListener) Addr() net.Addr            { return &net.TCPAddr{} }

func TestRunEndsWhenTheInterfaceIsLost(t *testing.T) {
	t.Parallel()
	lo := netInterface{1, "lo", prefixes("127.0.0.1/8")}
	unread := errors.New("unread")
	tests := []struct {
		name  string
		later []netInterface
		err   error
		want  string // empty: the relay goes on
	}{
		{name: "unchanged", later: []netInterface{lo}},
		{name: "renamed, address gone", later: []netInterface{{index: 1, name: "other"}}},
		{name: "list not read", err: unread},
		{name: "gone", later: []netInterface{{index: 2, name: "eth0"}}, want: "lo (index 1) is gone"},
		{name: "recreated", later: []netInterface{{index: 7, name: "lo"}}, want: "its index changed from 1 to 7"},
		{name: "index taken by another", later: []netInterface{{index: 1, name: "eth1"}, {index: 7, name: "lo"}}, want: "recreated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := ClientConfig{
					Listen: netip.MustParseAddr("127.0.0.1"), Ports: []uint16{80}, Gateway: "gateway.test:443",
					TLS:   &tls.Config{MinVersion: tls.VersionTLS13},
					Token: func(context.Context) (string, error) { return "t", nil },
					ListenStream: func(context.Context, string, string) (net.Listener, error) {
						return &idleListener{closed: make(chan struct{})}, nil
					},
				}
				calls := 0
				list := func() ([]netInterface, error) {
					calls++
					if calls == 1 {
						return []netInterface{lo}, nil
					}
					return tt.later, tt.err
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				start := time.Now()
				done := make(chan error, 1)
				go func() { done <- run(ctx, c, list) }()
				time.Sleep(time.Minute)
				synctest.Wait()
				select {
				case err := <-done:
					if tt.want == "" {
						t.Fatalf("Run ended: %v", err)
					}
					if !errors.Is(err, ErrInterfaceLost) || !strings.Contains(err.Error(), tt.want) {
						t.Errorf("Run = %v, want %q", err, tt.want)
					}
					// It ended with the first check.
					if calls != 2 || time.Since(start) < interfaceCheck {
						t.Errorf("%d lists", calls)
					}
				default:
					if tt.want != "" {
						t.Fatal("Run goes on")
					}
					cancel()
					if err := <-done; !errors.Is(err, context.Canceled) {
						t.Errorf("Run = %v", err)
					}
				}
			})
		})
	}
}

// The interface found at the start is still there a moment later.
func TestSystemInterfaceIsNotLost(t *testing.T) {
	t.Parallel()
	all, err := systemInterfaces()
	if err != nil {
		t.Fatal(err)
	}
	c := ClientConfig{Listen: netip.MustParseAddr("127.0.0.1")}
	device, _, err := c.confine(all, true)
	if err != nil {
		t.Fatal(err)
	}
	again, err := systemInterfaces()
	if err != nil {
		t.Fatal(err)
	}
	if device.index == 0 || lost(again, device) != nil {
		t.Errorf("index %d: %v", device.index, lost(again, device))
	}
}

// A query is never left on a stream that takes none: nothing would answer it or
// forget it.
func TestNoQueryOnAStreamOutOfUse(t *testing.T) {
	t.Parallel()
	m := &mux{pending: map[uint16]query{}}
	for name, s := range map[string]*dnsStream{"dropped": {dead: true}, "retired": {retired: true}} {
		if _, err := m.register(datagram{msg: []byte(testQuery)}, s); !errors.Is(err, errStreamGone) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(m.pending) != 0 {
		t.Errorf("%d queries kept", len(m.pending))
	}
}
