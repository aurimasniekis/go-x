//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// openFlow is a connection in use through the gateway: read blocks until the
// gateway cuts it or the upstream goes on.
type openFlow struct {
	kind  string
	read  func() error // nil for a clean end
	close func()
}

var flowKinds = []string{"http1 download", "http2 stream", "tunnel"}

// open starts a flow of the kind for the user. The upstream has sent one line.
func (e *env) open(kind, user string) openFlow {
	e.t.Helper()
	if kind == "tunnel" {
		e.decider.Set(allowTunnels)
		conn, reply := e.connect(user, e.server.Addr())
		if reply.StatusCode != http.StatusOK {
			e.t.Fatalf("CONNECT: %d", reply.StatusCode)
		}
		// Plain bytes through the tunnel.
		if _, err := io.WriteString(conn, "GET /stream HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
			e.t.Fatal(err)
		}
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				e.t.Fatal(err)
			}
			if line == "first\n" {
				break
			}
		}
		return openFlow{kind, func() error {
			for {
				line, err := r.ReadString('\n')
				switch {
				case line == "last\n":
					return nil
				case err != nil:
					return err
				}
			}
		}, func() { _ = conn.Close() }}
	}
	url := e.server.PlainURL("/stream")
	if kind == "http2 stream" {
		url = e.server.URL("/stream")
	}
	c := e.client(user)
	body := openStream(e.t, c, url)
	return openFlow{kind, func() error {
		rest, err := io.ReadAll(body)
		if err == nil && string(rest) != "last\n" {
			return errors.New("the response ended cleanly but short")
		}
		return err
	}, c.CloseIdleConnections}
}

// allowTunnels passes every CONNECT through; the gateway of the test has an
// exception for the plain server.
func allowTunnels(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
	return gateway.Verdict{Allow: true, Passthrough: true}, nil
}

func newFlowEnv(t *testing.T, opts ...gateway.Option) *env {
	t.Helper()
	// The plain server of the upstream is the tunnels' destination.
	return newEnv(t, append([]gateway.Option{
		gateway.WithTunnelExceptions(func(gateway.Operation) bool { return true }),
	}, opts...)...)
}

// wantCut checks that the flow ends, not cleanly, and why.
func (e *env) wantCut(f openFlow, code string) {
	e.t.Helper()
	err := f.read()
	var ne net.Error
	switch {
	case err == nil:
		e.t.Errorf("%s ended cleanly", f.kind)
	case errors.As(err, &ne) && ne.Timeout():
		e.t.Errorf("%s was not cut: %v", f.kind, err)
	}
	protocol := gateway.ProtocolHTTP
	if f.kind == "tunnel" {
		protocol = gateway.ProtocolConnect
	}
	if s := e.ended(protocol); s.Code != code {
		e.t.Errorf("%s ended with %q, want %q", f.kind, s.Code, code)
	}
}

func TestDisconnect(t *testing.T) {
	t.Parallel()
	for _, kind := range flowKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := newFlowEnv(t)
			f := e.open(kind, "alice")
			other := e.open("http1 download", "bob")
			if n := e.gateway.Disconnect("alice"); n == 0 {
				t.Fatal("nothing was disconnected")
			}
			e.wantCut(f, "disconnected")
			close(e.up.release)
			if err := other.read(); err != nil {
				t.Errorf("another identity was cut: %v", err)
			}
		})
	}
}

func TestInvalidate(t *testing.T) {
	t.Parallel()
	for _, kind := range flowKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := newFlowEnv(t)
			f := e.open(kind, "alice")
			before := len(e.decider.Calls())
			deny := atomic.Bool{}
			asked := make(chan gatewaytest.Call, 10)
			e.decider.Set(func(_ context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
				asked <- gatewaytest.Call{Operation: op, First: first}
				return gateway.Verdict{Allow: !deny.Load(), Passthrough: true}, nil
			})

			e.gateway.Invalidate() // still allowed
			original := e.decider.Calls()[before-1].Operation
			again := <-asked
			for again.Operation.Protocol != original.Protocol { // the connection's own
				again = <-asked
			}
			if again.First || again.Operation.FlowID != original.FlowID || again.Operation.BodyDigest != nil {
				t.Errorf("re-decision: first %v, %+v", again.First, again.Operation)
			}

			deny.Store(true)
			e.gateway.Invalidate()
			e.wantCut(f, "revoked")
		})
	}
}

func TestRevalidateWithoutAnEvent(t *testing.T) {
	t.Parallel()
	for _, every := range []time.Duration{0, 5 * time.Second} {
		t.Run(every.String(), func(t *testing.T) {
			t.Parallel()
			clk := newTestClock()
			e := newFlowEnv(t, gateway.WithClock(clk))
			e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
				return gateway.Verdict{Allow: true, Revalidate: every}, nil
			})
			f := e.open("http2 stream", "alice")
			want := every
			if want == 0 {
				want = time.Minute
			}
			clk.await(t, want)
			e.decider.Set(nil)
			clk.Advance(want)
			e.wantCut(f, "revoked")
		})
	}
}

// An open flow is decided again at the shorter of the gateway's interval and
// the Verdict's.
func TestRevalidationInterval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		gateway time.Duration // 0 leaves the default
		verdict time.Duration
		want    time.Duration
	}{
		{"verdict longer than the gateway's", 10 * time.Second, time.Minute, 10 * time.Second},
		{"verdict shorter than the default", 0, 5 * time.Second, 5 * time.Second},
		{"verdict longer than the default", 0, 5 * time.Minute, time.Minute},
		{"no verdict, default", 0, 0, time.Minute},
		{"no verdict", 10 * time.Second, 0, 10 * time.Second},
		{"negative verdict", 10 * time.Second, -time.Second, 10 * time.Second},
		{"verdict below the minimum", 0, time.Millisecond, time.Second},
		{"verdict above a long gateway interval", 2 * time.Hour, 3 * time.Hour, 2 * time.Hour},
		{"verdict below a long gateway interval", 2 * time.Hour, time.Hour, time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newTestClock()
			// A decide timeout that no wanted interval equals.
			opts := []gateway.Option{gateway.WithClock(clk), gateway.WithDecideTimeout(7 * time.Second)}
			if tt.gateway != 0 {
				opts = append(opts, gateway.WithRevalidate(tt.gateway))
			}
			e := newEnv(t, opts...)
			again := make(chan struct{}, 10)
			e.decider.Set(func(_ context.Context, _ gateway.Operation, first bool) (gateway.Verdict, error) {
				if !first {
					again <- struct{}{}
				}
				return gateway.Verdict{Allow: true, Revalidate: tt.verdict}, nil
			})
			e.open("http2 stream", "alice")
			// Twice: the interval holds after a re-decision too.
			for range 2 {
				clk.await(t, tt.want)
				clk.Advance(tt.want)
				awaitRedecision(t, again)
			}
		})
	}
}

// A re-decision that returns a longer interval does not make the next one
// later than the gateway's.
func TestRevalidationIntervalAfterALongerVerdict(t *testing.T) {
	t.Parallel()
	for _, kind := range flowKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			clk := newTestClock()
			e := newFlowEnv(t, gateway.WithClock(clk), gateway.WithDecideTimeout(7*time.Second),
				gateway.WithRevalidate(10*time.Second))
			e.open(kind, "alice")
			clk.await(t, 10*time.Second)
			for len(clk.asked) > 0 { // the other timers of the first decisions
				<-clk.asked
			}
			again := make(chan struct{}, 10)
			e.decider.Set(func(_ context.Context, _ gateway.Operation, first bool) (gateway.Verdict, error) {
				if !first {
					again <- struct{}{}
				}
				return gateway.Verdict{Allow: true, Passthrough: true, Revalidate: time.Hour}, nil
			})
			e.gateway.Invalidate()
			awaitRedecision(t, again)
			for range 2 {
				clk.await(t, 10*time.Second)
				clk.Advance(10 * time.Second)
				awaitRedecision(t, again)
			}
		})
	}
}

func awaitRedecision(t *testing.T, again <-chan struct{}) {
	t.Helper()
	select {
	case <-again:
	case <-time.After(10 * time.Second):
		t.Fatal("the flow was not decided again")
	}
}

func TestRedecisionThatChangesTheCredential(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		first, second gateway.Verdict
	}{
		{"other credential", gateway.Verdict{Allow: true, Credential: "a"}, gateway.Verdict{Allow: true, Credential: "b"}},
		{"own credentials no longer kept", gateway.Verdict{Allow: true, KeepClientCredentials: true}, gateway.Verdict{Allow: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithCredentials(&credentials{}))
			answer := func(v gateway.Verdict) gateway.DeciderFunc {
				return func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return v, nil }
			}
			e.decider.Set(answer(tt.first))
			f := e.open("http2 stream", "alice")
			e.decider.Set(answer(tt.second))
			e.gateway.Invalidate()
			e.wantCut(f, "revoked")
		})
	}
}

func TestStuckRedecisionCutsTheFlow(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	e := newEnv(t, gateway.WithClock(clk), gateway.WithDecideTimeout(7*time.Second))
	f := e.open("http2 stream", "alice")
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		<-stuck // ignores its context
		return gateway.Verdict{Allow: true}, nil
	})
	for len(clk.asked) > 0 { // the timers of the first decisions
		<-clk.asked
	}
	e.gateway.Invalidate()
	clk.await(t, 7*time.Second)
	clk.Advance(7 * time.Second)
	e.wantCut(f, "revoked")
}

// A Decider that gives up on a slow body, or never looks at its context, must
// not leave the request waiting for the client.
func TestDecisionTimeoutWhileTheBodyIsRead(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	reading := make(chan struct{})
	read := make(chan error, 1)
	decider := gatewaytest.NewDecider(func(ctx context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		close(reading)
		_, err := op.BodyDigest(context.WithoutCancel(ctx), 100)
		read <- err
		return gateway.Verdict{Allow: true}, nil
	})
	e := newEnv(t, gateway.WithDecider(decider), gateway.WithClock(clk), gateway.WithDecideTimeout(7*time.Second))
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, err = io.WriteString(conn, "POST "+e.server.PlainURL("/x")+" HTTP/1.1\r\nHost: x\r\n"+
		"Proxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\nContent-Length: 50\r\n\r\npartial")
	if err != nil {
		t.Fatal(err)
	}
	<-reading
	clk.await(t, 7*time.Second)
	clk.Advance(7 * time.Second)
	resp := readResponse(t, conn) //nolint:bodyclose // the connection is closed
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status %d", resp.StatusCode)
	}
	if err := <-read; err == nil {
		t.Error("the digest of a partial body was given")
	}
	if e.up.count() != 0 {
		t.Error("the upstream was reached")
	}
}

func TestIdentityExpiry(t *testing.T) {
	t.Parallel()
	for _, kind := range flowKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			clk := newTestClock()
			e := newFlowEnv(t, gateway.WithClock(clk), gateway.WithAuthenticator(gatewaytest.Authenticator{
				"alice": {ID: "alice", ExpiresAt: clk.Now().Add(90 * time.Minute)},
			}), gateway.WithIdleTimeout(3*time.Hour), gateway.WithRevalidate(2*time.Hour))
			f := e.open(kind, "alice")
			clk.Advance(90 * time.Minute)
			e.wantCut(f, "identity_expired")
		})
	}
}

// The policy changes while the first decision is being made: the flow is
// registered, the sweep has nothing to decide yet, and the old answer must not
// start anything.
func TestPolicyChangeDuringTheDecision(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		allowsAfter bool
		status      int
	}{
		{"now denied", false, 403},
		{"still allowed", true, 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			entered, proceed := make(chan struct{}), make(chan struct{})
			calls := make(chan gatewaytest.Call, 10)
			decider := gatewaytest.NewDecider(func(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
				calls <- gatewaytest.Call{Operation: op, First: first}
				if !first {
					return gateway.Verdict{Allow: tt.allowsAfter, Credential: "new"}, nil
				}
				close(entered)
				<-proceed
				return gateway.Verdict{Allow: true, Credential: "old"}, nil // the old policy
			})
			creds := &credentials{}
			e := newEnv(t, gateway.WithDecider(decider), gateway.WithCredentials(creds))
			c := e.client("alice")
			type answer struct {
				status int
				body   string
				err    error
			}
			done := make(chan answer, 1)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.server.PlainURL("/x"), nil)
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				resp, err := c.Do(req)
				if err != nil {
					done <- answer{err: err}
					return
				}
				defer func() { _ = resp.Body.Close() }()
				body, err := io.ReadAll(resp.Body)
				done <- answer{resp.StatusCode, string(body), err}
			}()
			<-entered
			e.gateway.Invalidate()
			close(proceed)

			got := <-done
			if got.err != nil || got.status != tt.status {
				t.Fatalf("got %d, %v; want %d", got.status, got.err, tt.status)
			}
			// Only deciding again before anything is sent gives these: a
			// later cut would say "revoked", and the old verdict names the old
			// credential.
			if !tt.allowsAfter && refusalCode(got.body) != "denied" {
				t.Errorf("refused as %q", got.body)
			}
			if attached, _ := creds.calls(); tt.allowsAfter && (len(attached) != 1 || !strings.Contains(attached[0], " new ")) {
				t.Errorf("attached %v", attached)
			}
			first, second := <-calls, <-calls
			if !first.First || second.First || second.Operation.FlowID != first.Operation.FlowID || second.Operation.BodyDigest != nil {
				t.Errorf("calls: %+v then %+v", first, second)
			}
			if n := e.up.count(); (n == 1) != tt.allowsAfter {
				t.Errorf("%d requests reached the upstream", n)
			}
		})
	}
}

// A Disconnect that arrives between the authentication and the registration of
// the flow still stops it.
func TestDisconnectDuringAuthentication(t *testing.T) {
	t.Parallel()
	entered, proceed := make(chan struct{}), make(chan struct{})
	auth := gateway.AuthenticatorFunc(func(context.Context, *http.Request) (gateway.Identity, error) {
		close(entered)
		<-proceed
		return gateway.Identity{ID: "alice"}, nil
	})
	e := newEnv(t, gateway.WithAuthenticator(auth))
	answered := make(chan int, 1)
	c := e.client("alice")
	go func() {
		code, _ := status(t.Context(), c, e.server.PlainURL("/x"))
		answered <- code
	}()
	<-entered
	e.gateway.Disconnect("alice")
	close(proceed)
	if got := <-answered; got != http.StatusForbidden || e.up.count() != 0 {
		t.Errorf("status %d, %d requests upstream", got, e.up.count())
	}
}

func TestCutBeforeTheResponse(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	arrived := make(chan struct{})
	e.up.respond = func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}
	go func() {
		<-arrived
		e.gateway.Disconnect("alice")
	}()
	// Plain HTTP: an inspected connection is closed as a whole.
	resp, body := get(t, e.client("alice"), e.server.PlainURL("/slow"))
	wantRefusal(t, resp, body, 403, "disconnected")
}

func TestCutWhileTheClientIsSlowToSend(t *testing.T) {
	t.Parallel()
	for name, digest := range map[string]bool{"while deciding": true, "while sending": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reading := make(chan struct{})
			decider := gatewaytest.NewDecider(func(ctx context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
				close(reading)
				if digest {
					if _, err := op.BodyDigest(ctx, 100); err != nil {
						return gateway.Verdict{}, err
					}
				}
				return gateway.Verdict{Allow: true}, nil
			})
			e := newEnv(t, gateway.WithDecider(decider))
			conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
			_, err = io.WriteString(conn, "POST "+e.server.PlainURL("/x")+" HTTP/1.1\r\nHost: x\r\n"+
				"Proxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\nContent-Length: 50\r\n\r\npartial")
			if err != nil {
				t.Fatal(err)
			}
			<-reading
			e.gateway.Disconnect("alice")
			if s := e.ended(gateway.ProtocolHTTP); s.Code != "disconnected" {
				t.Errorf("summary %+v", s)
			}
		})
	}
}

func TestClientLeaves(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.server.URL("/stream"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.client("alice").Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	cancel()
	if s := e.ended(gateway.ProtocolHTTP); s.Code != "client_gone" {
		t.Errorf("summary %+v", s)
	}
}

func TestShutdownWaits(t *testing.T) {
	t.Parallel()
	for _, kind := range flowKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := newFlowEnv(t)
			f := e.open(kind, "alice")
			done := make(chan error, 1)
			go func() { done <- e.gateway.Shutdown(context.Background()) }()
			// New requests are refused while the flow goes on.
			for {
				resp, body := get(t, e.client("bob"), e.server.PlainURL("/x"))
				if resp.StatusCode == http.StatusServiceUnavailable {
					wantRefusal(t, resp, body, 503, "shutting_down")
					break
				}
			}
			select {
			case err := <-done:
				t.Fatalf("Shutdown returned with a flow open: %v", err)
			default:
			}
			close(e.up.release)
			if err := f.read(); err != nil {
				t.Errorf("the flow was cut: %v", err)
			}
			f.close() // a tunnel ends when both sides are done with it
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Shutdown: %v", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("Shutdown did not return")
			}
			if n := e.gateway.Stats().Flows; n != 0 {
				t.Errorf("%d flows left", n)
			}
		})
	}
}

func TestShutdownCutsAtTheDeadline(t *testing.T) {
	t.Parallel()
	for _, kind := range flowKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := newFlowEnv(t)
			f := e.open(kind, "alice")
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := e.gateway.Shutdown(ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("Shutdown: %v", err)
			}
			if n := e.gateway.Stats().Flows; n != 0 {
				t.Errorf("%d flows left", n)
			}
			e.wantCut(f, "shutting_down")
		})
	}
}
