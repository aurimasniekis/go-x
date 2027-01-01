//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

type panickingResolver struct{}

func (panickingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	panic("resolver")
}

func TestAPanicInATunnelLeavesAnEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithTLSMode(gateway.TLSSelective), gateway.WithResolver(panickingResolver{}))
	e.decider.Set(allow(gateway.Verdict{Allow: true, Passthrough: true}))
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	target := e.server.TLSAddr()
	_, err = io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if s := e.ended(gateway.ProtocolConnect); s.Code != "internal_error" {
		t.Errorf("summary %+v", s)
	}
	events := e.audit.Events()
	if len(events) != 2 || events[1].Action != "gateway.end" || events[1].Outcome != audit.OutcomeFailure {
		t.Errorf("events %+v", events)
	}
	if e.up.count() != 0 {
		t.Error("the upstream was reached")
	}
}

// hookSink calls a function at the first end record of a request, which is
// after its response has been sent and before its handler returns.
type hookSink struct {
	once sync.Once
	hook func()
}

func (s *hookSink) Write(_ context.Context, ev audit.Event) error {
	if ev.Action != "gateway.allow" && ev.Action != "gateway.deny" && ev.Details["method"] != nil {
		s.once.Do(s.hook)
	}
	return nil
}

func TestACutAfterTheResponseKeepsTheConnection(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"proxy", "endpoint"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			sink := &hookSink{}
			hooked := make(chan struct{})
			// The context of the first request, which ends when the
			// server gives up on its connection.
			var once sync.Once
			connection := make(chan context.Context, 1)
			watching := func(a gateway.Authenticator) gateway.Authenticator {
				return gateway.AuthenticatorFunc(func(ctx context.Context, r *http.Request) (gateway.Identity, error) {
					once.Do(func() { connection <- r.Context() })
					return a.Authenticate(ctx, r)
				})
			}
			users := gatewaytest.Authenticator{"alice": {ID: "alice"}}
			e := newEnv(t, gateway.WithAudit(audit.New(sink)), gateway.WithAuthenticator(watching(users)))
			redecided := make(chan struct{})
			e.decider.Set(func(_ context.Context, _ gateway.Operation, first bool) (gateway.Verdict, error) {
				if !first {
					close(redecided)
					return gateway.Verdict{Code: "now_refused"}, nil
				}
				return gateway.Verdict{Allow: true}, nil
			})
			sink.hook = func() {
				e.gateway.Invalidate()
				select {
				case <-redecided:
				case <-time.After(10 * time.Second):
					t.Error("no re-decision")
				}
				// The flow is cut by now, or is cut here.
				e.gateway.CutWhere(func(gateway.Flow) bool { return true })
				// A cut that harms the connection ends its context while
				// the handler is still running. Nothing tells that it will
				// not, so this waits a moment.
				select {
				case <-(<-connection).Done():
					t.Error("the cut harmed the connection")
				case <-time.After(200 * time.Millisecond):
				}
				e.decider.Set(allow(gateway.Verdict{Code: "now_refused"}))
				close(hooked)
			}

			address := e.proxy.Addr()
			request := "GET http://" + e.server.Addr() + "/x HTTP/1.1\r\nHost: " + e.server.Addr() + "\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\n"
			if way == "endpoint" {
				s := serveEndpoints(t, e, false, gateway.EndpointConfig{
					Endpoints:       []gateway.Endpoint{e.endpoint("api", "")},
					Authenticator:   watching(bearer(e)),
					IdentityHeaders: []string{"Authorization"},
				})
				address = s.server.Listener.Addr().String()
				request = "GET /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n"
			}
			resp, body, conn := raw(t, address, request)
			if resp.StatusCode != http.StatusOK || body != "ok" {
				t.Fatalf("%d %q", resp.StatusCode, body)
			}
			// Sent any earlier, the request would reach the server's
			// own read, which then has stopped.
			<-hooked
			resp, body = send(t, conn, request)
			if resp.StatusCode != http.StatusForbidden || body == "" || e.up.count() != 1 {
				t.Errorf("the next request: %d %q", resp.StatusCode, body)
			}
			if s := e.ended(gateway.ProtocolHTTP); s.Code != "" {
				t.Errorf("first %+v", s)
			}
			if s := e.ended(gateway.ProtocolHTTP); s.Code != "now_refused" {
				t.Errorf("second %+v", s)
			}
		})
	}
}

func TestSentUpstream(t *testing.T) {
	t.Parallel()
	// redecided returns what the re-decision of the flow was told.
	watch := func(e *env, v gateway.Verdict) (first, again chan gateway.Operation) {
		first, again = make(chan gateway.Operation, 10), make(chan gateway.Operation, 10)
		e.decider.Set(func(_ context.Context, op gateway.Operation, isFirst bool) (gateway.Verdict, error) {
			if isFirst {
				first <- op
			} else {
				again <- op
			}
			return v, nil
		})
		return first, again
	}
	t.Run("sent", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		first, again := watch(e, gateway.Verdict{Allow: true})
		openStream(t, e.client("alice"), e.server.PlainURL("/stream"))
		e.gateway.Invalidate()
		if op := <-first; op.SentUpstream {
			t.Error("a first decision says sent")
		}
		if op := <-again; !op.SentUpstream {
			t.Error("the re-decision of a stream says not sent")
		}
		e.up.release <- struct{}{}
	})
	t.Run("not yet sent", func(t *testing.T) {
		t.Parallel()
		atAttach, release := make(chan struct{}), make(chan struct{})
		e := newEnv(t, gateway.WithCredentials(attaching(func(context.Context, string, string, *http.Request) (func(int), error) {
			close(atAttach)
			<-release
			return func(int) {}, nil
		})))
		_, again := watch(e, gateway.Verdict{Allow: true, Credential: "c"})
		done := make(chan struct{})
		c := e.client("alice")
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.server.PlainURL("/x"), nil)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer close(done)
			if resp, err := c.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()
		<-atAttach
		e.gateway.Invalidate()
		if op := <-again; op.SentUpstream || e.up.count() != 0 {
			t.Error("says sent while the credential is being attached")
		}
		close(release)
		<-done
	})
	t.Run("tunnel", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, gateway.WithTLSMode(gateway.TLSSelective))
		_, again := watch(e, gateway.Verdict{Allow: true, Passthrough: true})
		if _, reply := e.connect("alice", e.server.TLSAddr()); reply.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT: %d", reply.StatusCode)
		}
		e.gateway.Invalidate()
		if op := <-again; !op.SentUpstream {
			t.Error("an open tunnel says not sent")
		}
	})
}
