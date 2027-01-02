//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"bufio"
	"context"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// A limit at the top of the range must not overflow.
func TestHugeLimits(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		verdict gateway.Verdict
		opts    []gateway.Option
	}{
		"verdict":  {gateway.Verdict{Allow: true, MaxBody: math.MaxInt64}, nil},
		"gateway":  {gateway.Verdict{Allow: true}, []gateway.Option{gateway.WithMaxBody(math.MaxInt64)}},
		"buffered": {gateway.Verdict{Allow: true}, []gateway.Option{gateway.WithMaxBufferedBody(math.MaxInt64)}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decider := gatewaytest.NewDecider(func(ctx context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
				if op.BodyDigest != nil {
					if _, err := op.BodyDigest(ctx, math.MaxInt64); err != nil {
						return gateway.Verdict{}, err
					}
				}
				return tt.verdict, nil
			})
			e := newEnv(t, append(tt.opts, gateway.WithDecider(decider))...)
			for _, body := range []string{"", "hello"} {
				for _, declared := range []bool{true, false} {
					var r io.Reader = strings.NewReader(body)
					if !declared {
						r = io.MultiReader(r)
					}
					resp, got := do(t, e.client("alice"), http.MethodPost, e.server.URL("/x"), r, nil)
					if resp.StatusCode != http.StatusOK {
						t.Fatalf("%q declared %v: %d %q", body, declared, resp.StatusCode, got)
					}
					if _, sent := e.up.last(t); sent != body {
						t.Errorf("declared %v: upstream got %q, want %q", declared, sent, body)
					}
				}
			}
		})
	}
}

func TestShorterIntervalAfterInvalidate(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	e := newEnv(t, gateway.WithClock(clk), gateway.WithRevalidate(2*time.Hour))
	every := func(d time.Duration) gateway.DeciderFunc {
		return func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			return gateway.Verdict{Allow: true, Revalidate: d}, nil
		}
	}
	e.decider.Set(every(time.Hour))
	f := e.open("http2 stream", "alice")
	clk.await(t, time.Hour)
	e.decider.Set(every(5 * time.Second))
	e.gateway.Invalidate()
	clk.await(t, 5*time.Second)
	e.decider.Set(nil)
	clk.Advance(5 * time.Second)
	e.wantCut(f, "revoked")
}

func TestTunnelIsCutWhenItsPermissionChanges(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]gateway.Verdict{
		"no Passthrough": {Allow: true},
		"a credential":   {Allow: true, Passthrough: true, Credential: "c"},
		"a body limit":   {Allow: true, Passthrough: true, MaxBody: 1},
	} {
		for _, mode := range []gateway.TLSMode{gateway.TLSRequired, gateway.TLSPassthrough} {
			t.Run(name+" "+mode.String(), func(t *testing.T) {
				t.Parallel()
				e := newFlowEnv(t, gateway.WithTLSMode(mode))
				f := e.open("tunnel", "alice")
				e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return after, nil })
				e.gateway.Invalidate()
				e.wantCut(f, "revoked")
			})
		}
	}
}

func TestWithoutARecorder(t *testing.T) {
	t.Parallel()
	unaudited := []gateway.Option{gateway.WithUnauditedCredentials()}
	tests := []struct {
		name    string
		opts    []gateway.Option
		verdict gateway.Verdict
		status  int
	}{
		{"plain request", nil, gateway.Verdict{}, 200},
		{"credential", nil, gateway.Verdict{Credential: "c"}, 503},
		{"audit required", nil, gateway.Verdict{AuditRequired: true}, 503},
		{"credential, unaudited", unaudited, gateway.Verdict{Credential: "c"}, 200},
		{"audit required, unaudited", unaudited, gateway.Verdict{AuditRequired: true}, 503},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			creds := &credentials{}
			v := tt.verdict
			v.Allow = true
			e := newEnv(t, append(tt.opts, gateway.WithAudit(nil), gateway.WithCredentials(creds),
				gateway.WithDecider(gatewaytest.NewDecider(
					func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
						if op.Protocol == gateway.ProtocolConnect {
							return gateway.Verdict{Allow: true}, nil
						}
						return v, nil
					})))...)
			resp, body := get(t, e.client("alice"), e.server.URL("/x"))
			if resp.StatusCode != tt.status || tt.status != 200 && refusalCode(body) != "audit_unavailable" {
				t.Fatalf("got %d %q", resp.StatusCode, body)
			}
			e.ended(gateway.ProtocolHTTP)
			if attached, _ := creds.calls(); tt.status != 200 && (len(attached) != 0 || e.up.count() != 0) {
				t.Errorf("attached %v, %d requests upstream", attached, e.up.count())
			}
		})
	}
}

func TestGatewayNeverDialsItself(t *testing.T) {
	t.Parallel()
	loopback := netip.MustParseAddr("127.0.0.1")
	allow := gateway.WithNetPolicy(netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}})
	listen := func(t *testing.T) net.Listener {
		t.Helper()
		l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l
	}
	blocked := func(t *testing.T, e *env, target string) {
		t.Helper()
		resp, body := get(t, e.client("alice"), "http://"+target+"/x")
		wantRefusal(t, resp, body, http.StatusForbidden, "address_blocked")
	}
	t.Run("the address a request arrived on", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, allow, gateway.WithIPLiterals())
		_, port, _ := net.SplitHostPort(e.proxy.Addr())
		blocked(t, e, gatewaytest.Host+":"+port)
		blocked(t, e, e.proxy.Addr())
		// The listener may be on every address, so all of them count.
		blocked(t, e, "127.0.0.2:"+port)
		// Tunnels too.
		tunnel := newEnv(t, allow, gateway.WithTLSMode(gateway.TLSPassthrough),
			gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Passthrough: true})))
		_, port, _ = net.SplitHostPort(tunnel.proxy.Addr())
		_, reply := tunnel.connect("alice", gatewaytest.Host+":"+port)
		body, _ := io.ReadAll(reply.Body)
		wantRefusal(t, reply, string(body), http.StatusForbidden, "address_blocked")
	})
	t.Run("a listener with no request yet", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, allow)
		l := listen(t)
		e.gateway.Serving(l.Addr())
		_, port, _ := net.SplitHostPort(l.Addr().String())
		blocked(t, e, gatewaytest.Host+":"+port)
	})
	for name, ip := range map[string]netip.Addr{"a further address": loopback, "every address": netip.IPv4Unspecified()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := listen(t)
			n, _ := netip.ParseAddrPort(l.Addr().String())
			e := newEnv(t, allow, gateway.WithRefusedAddresses(netip.AddrPortFrom(ip, n.Port())))
			blocked(t, e, gatewaytest.Host+":"+strconv.Itoa(int(n.Port())))
		})
	}
}

func TestCredentialsMayNotChangeTheRequest(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		change  func(*http.Request)
		refused bool
	}{
		"header": {func(r *http.Request) { r.Header.Set("X-Signature", "s") }, false},
		"query":  {func(r *http.Request) { r.URL.RawQuery = "key=s" }, false},
		"method": {func(r *http.Request) { r.Method = http.MethodDelete }, true},
		"scheme": {func(r *http.Request) { r.URL.Scheme = "http" }, true},
		"url":    {func(r *http.Request) { r.URL.Host = gatewaytest.OtherHost }, true},
		"host":   {func(r *http.Request) { r.Host = gatewaytest.OtherHost }, true},
		"path":   {func(r *http.Request) { r.URL.Path, r.URL.RawPath = "/other", "" }, true},
		"opaque": {func(r *http.Request) { r.URL.Opaque = "/other" }, true},
		"user":   {func(r *http.Request) { r.URL.User = url.User("u") }, true},
		"body":   {func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")) }, true},
		"length": {func(r *http.Request) { r.ContentLength = 1 }, true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithCredentials(altering(tt.change)),
				gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Credential: "c"})))
			resp, body := get(t, e.client("alice"), e.server.URL("/x"))
			if tt.refused {
				wantRefusal(t, resp, body, http.StatusForbidden, "credential_refused")
				if e.up.count() != 0 {
					t.Error("the upstream was reached")
				}
			} else if resp.StatusCode != http.StatusOK {
				t.Errorf("got %d %q", resp.StatusCode, body)
			}
		})
	}
}

// net/http retries an idempotent request whose reused connection broke, with
// the body GetBody returns.
func TestRetryNeverSendsAnotherBody(t *testing.T) {
	t.Parallel()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bodies := make(chan string, 10)
	var served sync.WaitGroup
	served.Go(func() {
		for first := true; ; first = false {
			c, err := l.Accept()
			if err != nil {
				return
			}
			served.Go(func() {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				for n := 0; ; n++ {
					req, err := http.ReadRequest(r)
					if err != nil {
						return
					}
					body, _ := io.ReadAll(req.Body)
					bodies <- string(body)
					if first && n == 1 {
						return // breaks the reused connection
					}
					_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
				}
			})
		}
	})
	t.Cleanup(func() {
		_ = l.Close()
		served.Wait()
	})
	e := newEnv(t, gateway.WithCredentials(altering(func(r *http.Request) {
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("other")), nil }
	})), gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Credential: "c"})))
	_, port, _ := net.SplitHostPort(l.Addr().String())
	c := e.client("alice")
	for range 2 {
		do(t, c, http.MethodPost, "http://"+gatewaytest.Host+":"+port+"/x", strings.NewReader("judge"),
			http.Header{"Idempotency-Key": {"1"}})
		e.ended(gateway.ProtocolHTTP)
	}
	e.gateway.Disconnect("alice")
	for len(bodies) > 0 {
		if b := <-bodies; b != "judge" {
			t.Errorf("upstream got %q", b)
		}
	}
}

func TestAlteredRequestFinishesTheCredential(t *testing.T) {
	t.Parallel()
	statuses := make(chan int, 1)
	e := newEnv(t, gateway.WithCredentials(finishing{statuses}),
		gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Credential: "c"})))
	resp, body := get(t, e.client("alice"), e.server.PlainURL("/x"))
	wantRefusal(t, resp, body, http.StatusForbidden, "credential_refused")
	if got := <-statuses; got != 0 {
		t.Errorf("done(%d)", got)
	}
}

// finishing alters the method and reports what done is called with.
type finishing struct{ statuses chan int }

func (f finishing) Attach(_ context.Context, _, _ string, out *http.Request) (func(int), error) {
	out.Method = http.MethodDelete
	return func(status int) { f.statuses <- status }, nil
}

func TestFlowCanBeCutAfterAttachReplacedTheContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithCredentials(altering(func(r *http.Request) {
		*r = *r.WithContext(context.Background())
	})), gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Credential: "c"})))
	stream := openStream(t, e.client("alice"), e.server.PlainURL("/stream"))
	e.gateway.Disconnect("alice")
	if _, err := io.ReadAll(stream); err == nil {
		t.Error("the stream ended cleanly")
	}
}

// One request holds its turn with a Decider that never answers.
func TestSweepDeadlineWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	e := newEnv(t, gateway.WithClock(clk), gateway.WithDecideTimeout(time.Hour),
		gateway.WithSweepDeadline(20*time.Second), gateway.WithRevalidate(2*time.Hour))
	stream := openStream(t, e.client("alice"), e.server.PlainURL("/stream"))
	stuck, asked := make(chan struct{}), make(chan struct{}, 1)
	t.Cleanup(func() { close(stuck) })
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		asked <- struct{}{}
		<-stuck
		return gateway.Verdict{}, nil
	})
	for len(clk.asked) > 0 {
		<-clk.asked
	}
	e.gateway.Invalidate()
	<-asked
	clk.Advance(20 * time.Second)
	if _, err := io.ReadAll(stream); err == nil {
		t.Error("the stream ended cleanly")
	}
}

func TestRemovedTunnelExceptionCutsTheTunnel(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]func(){
		"removed": func() {},
		"panics":  func() { panic("boom") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var changed atomic.Bool
			e := newFlowEnv(t, gateway.WithTunnelExceptions(func(gateway.Operation) bool {
				if changed.Load() {
					after()
					return false
				}
				return true
			}))
			f := e.open("tunnel", "alice")
			changed.Store(true)
			e.gateway.Invalidate()
			e.wantCut(f, "revoked")
		})
	}
}

type altering func(*http.Request)

func (a altering) Attach(_ context.Context, _, _ string, out *http.Request) (func(int), error) {
	a(out)
	return func(int) {}, nil
}

func TestUnusableUpstreamStatus(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"000", "042", "099", "1000"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			served := make(chan struct{})
			go func() {
				defer close(served)
				c, err := l.Accept()
				if err != nil {
					return
				}
				defer func() { _ = c.Close() }()
				_, _ = c.Read(make([]byte, 4096))
				_, _ = io.WriteString(c, "HTTP/1.1 "+status+" Odd\r\nContent-Length: 0\r\n\r\n")
			}()
			t.Cleanup(func() {
				_ = l.Close()
				<-served
			})
			e := newEnv(t)
			_, port, _ := net.SplitHostPort(l.Addr().String())
			resp, body := get(t, e.client("alice"), "http://"+gatewaytest.Host+":"+port+"/x")
			wantRefusal(t, resp, body, http.StatusBadGateway, "upstream_error")
			if s := e.ended(gateway.ProtocolHTTP); s.Code != "upstream_error" {
				t.Errorf("summary %+v", s)
			}
			events := e.audit.Events()
			if last := events[len(events)-1]; last.Action != "gateway.end" || last.Reason != "upstream_error" {
				t.Errorf("last event %+v", last)
			}
		})
	}
}

func TestHeaderSpellings(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	addr := e.server.Addr()
	resp, body := e.raw("GET http://" + addr + "/x HTTP/1.1\r\nHost: " + addr + "\r\n" +
		"Proxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n" +
		"Connection: X_Named\r\nX-Named: 1\r\n" +
		"X-Forwarded-Uri: /other\r\nX_Forwarded_Prefix: /p\r\nContent_Length: 5\r\n" +
		"Transfer_Encoding: chunked\r\nProxy_Connection: x\r\nX_Http_Method_Override: PUT\r\nX-Keep: 1\r\n\r\n")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got %d %q", resp.StatusCode, body)
	}
	r, _ := e.up.last(t)
	for name := range r.Header {
		if name != "X-Keep" && name != "User-Agent" {
			t.Errorf("upstream got %s: %q", name, r.Header[name])
		}
	}
	if r.Header.Get("X-Keep") != "1" {
		t.Error("X-Keep was removed")
	}
}

// Flows that get no turn, or no answer, within the sweep deadline are cut.
func TestSweepDeadline(t *testing.T) {
	t.Parallel()
	const flows = 18 // two more than are asked about at once
	clk := newTestClock()
	e := newEnv(t, gateway.WithClock(clk), gateway.WithDecideTimeout(time.Hour),
		gateway.WithSweepDeadline(20*time.Second), gateway.WithRevalidate(2*time.Hour))
	var streams []io.Reader
	c := e.client("alice")
	for range flows {
		streams = append(streams, openStream(t, c, e.server.URL("/stream")))
	}
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		<-stuck // ignores its context
		return gateway.Verdict{}, nil
	})
	for len(clk.asked) > 0 {
		<-clk.asked
	}
	e.gateway.Invalidate()
	for range flows + 1 { // each stream and the connection wait
		clk.await(t, 20*time.Second)
	}
	clk.Advance(20 * time.Second)
	for i, s := range streams {
		if _, err := io.ReadAll(s); err == nil {
			t.Errorf("stream %d ended cleanly", i)
		}
	}
}
