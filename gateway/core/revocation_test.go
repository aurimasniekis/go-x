//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// lease answers both authenticators for one workload.
type lease struct {
	revoked atomic.Bool
	expires atomic.Pointer[time.Time]
}

func (l *lease) identity() (gateway.Identity, error) {
	if l.revoked.Load() {
		return gateway.Identity{}, errors.New("revoked")
	}
	id := gateway.Identity{ID: "alice"}
	if at := l.expires.Load(); at != nil {
		id.ExpiresAt = *at
	}
	return id, nil
}

// options authenticate proxy requests and connections by the lease.
func (l *lease) options() []gateway.Option {
	return []gateway.Option{
		gateway.WithAuthenticator(gateway.AuthenticatorFunc(
			func(context.Context, *http.Request) (gateway.Identity, error) { return l.identity() })),
		gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(
			func(context.Context, net.Conn) (gateway.Identity, error) { return l.identity() })),
	}
}

// refuseSecret is a rule that holds for every identity.
func refuseSecret(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
	return gateway.Verdict{Allow: op.Path != "/secret"}, nil
}

func wantStatus(t *testing.T, c *http.Client, url string, status int) {
	t.Helper()
	if resp, body := get(t, c, url); resp.StatusCode != status {
		t.Errorf("%s: got %d %q, want %d", url, resp.StatusCode, body, status)
	}
}

// A CONNECT is authenticated once: a revoked lease is not noticed inside the
// inspected connection, only by Disconnect.
func TestRevokedLeaseOnAnInspectedConnection(t *testing.T) {
	t.Parallel()
	l := &lease{}
	e := newEnv(t, l.options()...)
	c := e.client("alice")
	wantStatus(t, c, e.server.URL("/x"), http.StatusOK)

	l.revoked.Store(true)
	_, reply := e.connect("alice", e.server.TLSAddr())
	if reply.StatusCode != http.StatusProxyAuthRequired {
		t.Errorf("a new connection got %d", reply.StatusCode)
	}
	// The open one takes new requests, which the rules still judge.
	e.decider.Set(refuseSecret)
	wantStatus(t, c, e.server.URL("/y"), http.StatusOK)
	wantStatus(t, c, e.server.URL("/secret"), http.StatusForbidden)

	if n := e.gateway.Disconnect("alice"); n == 0 {
		t.Fatal("nothing was disconnected")
	}
	if s := e.ended(gateway.ProtocolConnect); s.Code != "disconnected" {
		t.Errorf("the connection ended with %q", s.Code)
	}
	if code, err := status(t.Context(), c, e.server.URL("/z")); err == nil {
		t.Errorf("a request after Disconnect got %d", code)
	}
}

// Without Disconnect the connection lasts until the expiry that was read when
// it was authenticated, also when the lease was renewed since.
func TestInspectedConnectionKeepsItsExpiry(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	l := &lease{}
	at := clk.Now().Add(15 * time.Minute)
	l.expires.Store(&at)
	e := newEnv(t, append(l.options(), gateway.WithClock(clk))...)
	c := e.client("alice")
	wantStatus(t, c, e.server.URL("/x"), http.StatusOK)

	renewed := at.Add(15 * time.Minute)
	l.expires.Store(&renewed)
	clk.Advance(15*time.Minute - time.Second)
	wantStatus(t, c, e.server.URL("/y"), http.StatusOK)
	l.revoked.Store(true)
	clk.Advance(time.Second)
	if s := e.ended(gateway.ProtocolConnect); s.Code != "identity_expired" {
		t.Errorf("the connection ended with %q", s.Code)
	}
}

// A transparent connection is authenticated once too, plain HTTP included.
// Plain requests to the proxy are authenticated one by one.
func TestRevokedLeaseAndPlainHTTP(t *testing.T) {
	t.Parallel()
	l := &lease{}
	e := newEnv(t, l.options()...)
	port := portOf(t, e.server.Addr())
	s := serve(t, e.gateway, port, on(port, gateway.ServiceHTTP))
	direct, proxied := s.client(t, nil), e.client("alice")
	wantStatus(t, direct, e.server.PlainURL("/x"), http.StatusOK)
	wantStatus(t, proxied, e.server.PlainURL("/x"), http.StatusOK)

	l.revoked.Store(true)
	wantStatus(t, direct, e.server.PlainURL("/y"), http.StatusOK)
	wantStatus(t, proxied, e.server.PlainURL("/y"), http.StatusProxyAuthRequired)
	if n := s.l.accepted.Load(); n != 1 {
		t.Errorf("%d transparent connections", n)
	}

	e.gateway.Disconnect("alice")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.server.PlainURL("/z"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := direct.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		t.Errorf("a request after Disconnect got %d", resp.StatusCode)
	}
}
