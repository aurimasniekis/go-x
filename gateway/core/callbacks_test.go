//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

type exitingResolver struct{}

func (exitingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	runtime.Goexit()
	return nil, nil
}

// net/http dials on a goroutine of its own, where nothing else would recover
// the Resolver: a panic would end the test process.
func TestAResolverThatPanicsOrExitsRefuses(t *testing.T) {
	t.Parallel()
	resolvers := map[string]gateway.Resolver{"panic": panickingResolver{}, "goexit": exitingResolver{}}
	for name, resolver := range resolvers {
		for _, way := range []string{"plain", "inspected", "endpoint", "tunnel"} {
			t.Run(name+" "+way, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t, gateway.WithResolver(resolver), gateway.WithTLSMode(gateway.TLSSelective))
				e.decider.Set(allow(gateway.Verdict{Allow: true, Passthrough: way == "tunnel"}))
				protocol := gateway.ProtocolHTTP
				var status int
				switch way {
				case "plain":
					resp, _ := get(t, e.client("alice"), e.server.PlainURL("/x"))
					status = resp.StatusCode
				case "inspected":
					resp, _ := get(t, e.client("alice"), e.server.URL("/x"))
					status = resp.StatusCode
				case "endpoint":
					resp, _ := api(t, e).get(t, "/api/x")
					status = resp.StatusCode
				case "tunnel":
					protocol = gateway.ProtocolConnect
					_, reply := e.connect("alice", e.server.TLSAddr())
					status = reply.StatusCode
				}
				if status != http.StatusBadGateway {
					t.Errorf("status %d", status)
				}
				// An inspected request has a connection around it, which
				// was let in.
				if s := e.ended(protocol); s.Code != "upstream_error" {
					t.Errorf("summary %+v", s)
				}
				if e.up.count() != 0 {
					t.Error("the upstream was reached")
				}
				events := e.audit.Events()
				last := events[len(events)-1]
				if last.Action != "gateway.end" || last.Reason != "upstream_error" {
					t.Errorf("events %+v", events)
				}
			})
		}
	}
}

// failingBody is a reader that an application has put around a request body.
type failingBody struct{ fail func() }

func (b failingBody) Read([]byte) (int, error) {
	b.fail()
	return 0, io.EOF
}

func (failingBody) Close() error { return nil }

// wrapped serves next with the request changed by around.
func wrapped(t *testing.T, next http.Handler, around func(http.ResponseWriter, *http.Request, http.Handler)) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		around(w, r, next)
	}))
	t.Cleanup(s.Close)
	return s
}

// net/http reads the body that goes upstream on a goroutine of its own.
func TestARequestBodyThatPanicsOrExitsRefuses(t *testing.T) {
	t.Parallel()
	failures := map[string]func(){"panic": func() { panic("body") }, "goexit": runtime.Goexit}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := api(t, e)
			server := wrapped(t, s.handler, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
				r.Body = failingBody{fail}
				next.ServeHTTP(w, r)
			})
			resp, body, _ := raw(t, server.Listener.Addr().String(),
				"POST /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\nContent-Length: 4\r\n\r\nbody")
			if resp.StatusCode != http.StatusBadRequest || refusalCode(body) != "bad_request" {
				t.Errorf("%d %s", resp.StatusCode, body)
			}
			if s := e.ended(gateway.ProtocolHTTP); s.Code != "bad_request" {
				t.Errorf("summary %+v", s)
			}
		})
	}
}

// hijackPanics is a writer of an application whose Hijack fails hard.
type hijackPanics struct{ http.ResponseWriter }

func (hijackPanics) Hijack() (net.Conn, *bufio.ReadWriter, error) { panic("hijack") }

func TestAPanicInATunnelLeavesAnEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithTLSMode(gateway.TLSSelective))
	e.decider.Set(allow(gateway.Verdict{Allow: true, Passthrough: true}))
	server := wrapped(t, e.gateway, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		next.ServeHTTP(hijackPanics{w}, r)
	})
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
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
}
